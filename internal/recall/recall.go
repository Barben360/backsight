// Package recall searches the memory across scopes (SPEC §4 Read scopes,
// §10.2): the current project with the transverse aliases and the projects
// its .backsight.toml relates, the whole bank
// and related projects, queried as separate calls so project memories are
// not crowded out, then merged by best score with a boost for the current
// project.
package recall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

const (
	// ProjectBoost is added to the score of the current project's memories.
	ProjectBoost = 0.05
	// MaxRelated caps the related projects searched (SPEC §4).
	MaxRelated = 6
	// MaxAsked caps the projects a caller asks for explicitly.
	MaxAsked = 10
	// DefaultMaxTokens: the memory text a server call returns at most when
	// the query sets none, as the reference hook (C12).
	DefaultMaxTokens = 1500
)

// Engine runs searches against one bank.
type Engine struct {
	Client     *hindsight.Client
	Bank       string
	Transverse []string      // aliases; the first is canonical
	Timeout    time.Duration // the whole search: every call and the raw fallback
	// Budget gives the search its Timeout; nil is context.WithTimeout
	// (tests end the budget on cue).
	Budget func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	Now    func() time.Time
	Boost  float64 // current-project boost; 0 = ProjectBoost (A.1 recall.project_boost)
	// Adjust is what this machine learned of the memories a search found,
	// asked once per search with every merged hit's id: a boost added to
	// a memory's score, or Hidden to drop it; an id it leaves out has
	// neither. Nil, or a nil answer (nothing learned): no boost, nothing
	// dropped, and no RankWithoutBoost.
	Adjust func(ids []string) map[string]Adjustment
}

// Adjustment is what Engine.Adjust learned of one memory.
type Adjustment struct {
	Boost  float64
	Hidden bool
}

// Query is one search.
type Query struct {
	Queries  []string
	Current  string   // the current project
	Linked   []string // the repository's .backsight.toml related: searched with the current project
	Projects []string // projects asked for explicitly (all searched, up to MaxAsked)
	Related  []string // projects matched in the entity index (up to MaxRelated)
	All      bool     // the whole bank only, no project scopes
	Limit    int      // 0: no limit
	// MaxTokens caps the memory text of each (scope, query) server call,
	// so how many candidates one call can bring; 0: DefaultMaxTokens.
	MaxTokens   int
	MinScore    float64 // on the boosted score
	MinReranker float64 // on the server's score (prompt recall: SPEC §10.2)
	// GlobalMinReranker: hits of projects that are neither the current one,
	// a transverse alias nor linked/asked/related need this score (0046 poisoning
	// defence: recall.global_min_score).
	GlobalMinReranker float64
	// Kinds asks the server, in the same calls, for the source facts of each
	// observation to fill Hit.Kinds (memory_search, backsight search).
	Kinds bool
	// Provenance asks for the same source facts to fill only Hit.Source:
	// the recalls whose hits are injected with their source (decision
	// 0089 P2). A raw fact's Source comes from its own tags either way.
	Provenance bool
}

// Hit is one merged result.
type Hit struct {
	ID       string  `json:"id"`
	Text     string  `json:"text"`
	Project  string  `json:"project"`
	Type     string  `json:"type"`
	Scope    string  `json:"scope"`
	Score    float64 `json:"score"`    // reranker + current-project boost + Boost
	Reranker float64 `json:"reranker"` // the server's score
	// Boost: what Engine.Adjust added to Score. RankWithoutBoost: the
	// hit's place without it, from 1, 0 when only the boost let it in;
	// only when the engine's Adjust answered.
	Boost            float64 `json:"boost,omitempty"`
	RankWithoutBoost int     `json:"rank_without_boost,omitempty"`
	// Date: when the memory happened, in the zone of the engine's clock
	// (EventDate); Mentioned: it is only the date the memory was last
	// mentioned. Zero when no date reads. Age: from Date to the search,
	// "" for no date or a date ahead.
	Date      time.Time `json:"date,omitzero"`
	Mentioned bool      `json:"mentioned,omitempty"`
	Age       string    `json:"age,omitempty"`
	// Kinds: the kinds (decision, pitfall...) of the facts the memory was
	// built from, or of the fact itself for a raw hit; only on a search that
	// asked for them (Query.Kinds). Subagent: some of those facts came from
	// a subagent's report.
	Kinds    []string `json:"kinds,omitempty"`
	Subagent bool     `json:"subagent,omitempty"`
	// Source: where the memory came from, one word (SourceOf), "" when
	// its tags do not say (decision 0089 P2).
	Source string `json:"source,omitempty"`
	// Sources: every source word Source sums up, each once and sorted
	// (SourcesOf: note and session where Source says mixed), for the
	// feedback journal; nil when unknown (an observation whose facts were
	// not asked for, or left out of the answer). Not part of any output.
	Sources []string `json:"-"`
	// Facts: the ids of the source facts of an observation, on a search
	// that read them (Query.Kinds, Query.Provenance); nil for a raw fact.
	// Not part of any output.
	Facts []string `json:"-"`
	// SameFact: the ids of the lower hits drawn from one of this hit's
	// source facts, best first, which take no place of their own
	// (collapseSameFact).
	SameFact []string `json:"same_fact,omitempty"`
	// ShownKinds: the kinds the feedback journal records with a show of
	// the hit (decision 0096 §2), as KindsOf reads them from a raw fact's
	// own tags or from every source fact of an observation; nil when
	// unknown (an observation whose facts were not asked for, or left out
	// of the answer, or facts carrying no kind tag), never a guess. Not
	// part of any output.
	ShownKinds []string `json:"-"`
}

// ScopeMeta is how one scope's calls went (telemetry, A.4).
type ScopeMeta struct {
	OK  bool   `json:"ok"`
	MS  int    `json:"ms"`
	Raw int    `json:"raw"` // results before the score floor
	Err string `json:"err,omitempty"`
	// Unauthorized: the server refused the API key.
	Unauthorized bool `json:"-"`
}

// Result of a search. Raw: some hits are raw facts, standing in for a scope
// that holds no observation yet (a project not consolidated yet, SPEC §4
// Reads).
type Result struct {
	Hits   []Hit                `json:"hits"`
	Scopes map[string]ScopeMeta `json:"scopes"`
	Raw    bool                 `json:"raw"`
	// QueryHits: for each query, in the order given, how many of Hits its
	// answers held (a hit two queries found counts for both; a blank
	// query, never sent, 0).
	QueryHits []int `json:"query_hits"`
	// TimedOut: a call failed because the search ran out of its own budget
	// (a server that accepted the connection and did not answer in time),
	// not because it was refused or the caller's context ended; another
	// scope may have answered.
	TimedOut bool `json:"timed_out,omitempty"`
}

type scope struct {
	name string
	tags []string
}

func (e *Engine) scopes(q Query) []scope {
	if q.All {
		return []scope{{name: "global"}}
	}
	own := []string{q.Current}
	for _, list := range [][]string{e.Transverse, q.Linked} {
		for _, p := range list {
			if p != "" && !contains(own, p) {
				own = append(own, p)
			}
		}
	}
	out := []scope{{name: "project", tags: projectTags(own)}, {name: "global"}}
	var related []string
	add := func(list []string, limit int) {
		n := 0
		for _, p := range list {
			if n < limit && p != "" && !contains(own, p) && !contains(related, p) {
				related, n = append(related, p), n+1
			}
		}
	}
	add(q.Projects, MaxAsked)
	add(q.Related, MaxRelated)
	if len(related) > 0 {
		out = append(out, scope{name: "related", tags: projectTags(related)})
	}
	return out
}

// Search runs every (scope, query) pair in parallel within one budget and
// merges the hits. A scope that answered without any observation is asked
// again for raw facts, still within the budget.
func (e *Engine) Search(ctx context.Context, q Query) Result {
	parent := ctx
	if e.Timeout > 0 {
		var cancel context.CancelFunc
		with := e.Budget
		if with == nil {
			with = context.WithTimeout
		}
		ctx, cancel = with(ctx, e.Timeout)
		defer cancel()
	}
	scopes := e.scopes(q)
	sourceTokens := 0
	switch {
	case q.Kinds: // a reader sees the kinds of every hit
		sourceTokens = hindsight.SourceFactsTokens
	case q.Provenance: // only the tags of the few hits a hook shows
		sourceTokens = hindsight.SourceFactsTagsTokens
	}
	answers := e.run(ctx, scopes, q.Queries, []string{"observation"}, sourceTokens, q.MaxTokens)
	res := Result{Scopes: map[string]ScopeMeta{}}
	var empty []scope
	for _, s := range scopes {
		if m := meta(answers, s.name); m.OK && m.Raw == 0 {
			empty = append(empty, s)
		}
	}
	if len(empty) > 0 && ctx.Err() == nil {
		raw := e.run(ctx, empty, q.Queries, []string{"world", "experience"}, 0, q.MaxTokens)
		for _, a := range raw {
			if len(a.hits) > 0 {
				res.Raw = true
			}
		}
		answers = append(answers, raw...)
	}
	best := map[string]Hit{}
	for _, a := range answers {
		m, seen := res.Scopes[a.scope]
		if !seen {
			m.OK = true
		}
		m.MS = max(m.MS, a.ms)
		if a.err != nil {
			var apiErr *hindsight.APIError
			m.OK, m.Err = false, a.err.Error()
			m.Unauthorized = errors.As(a.err, &apiErr) && apiErr.Kind == hindsight.Unauthorized
		}
		for _, r := range a.hits {
			m.Raw++
			if r.ID == "" {
				continue
			}
			h := e.hit(r, a.scope, q.Current)
			if q.Kinds {
				h.Kinds, h.Subagent = KindsOf(r.Tags, r.SourceTags)
			}
			h.Source = hitSource(r, sourceTokens > 0)
			h.Sources = hitSources(r, sourceTokens > 0)
			if sourceTokens > 0 && r.Type == "observation" {
				h.Facts = r.SourceFactIDs
			}
			h.ShownKinds = hitKinds(r, sourceTokens > 0)
			if q.GlobalMinReranker > 0 && h.Reranker < q.GlobalMinReranker && !e.near(q, h.Project) {
				continue
			}
			if prev, ok := best[h.ID]; h.Reranker >= q.MinReranker && (!ok || h.Score > prev.Score) {
				best[h.ID] = h
			}
		}
		res.Scopes[a.scope] = m
	}
	// The search's own deadline, not one its caller's context brought.
	if parent.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		for _, a := range answers {
			res.TimedOut = res.TimedOut || a.err != nil
		}
	}
	res.Hits = e.adjust(best, q.MinScore)
	if q.Limit > 0 && len(res.Hits) > q.Limit {
		res.Hits = res.Hits[:q.Limit]
	}
	res.QueryHits = queryHits(answers, len(q.Queries), res.Hits)
	return res
}

// queryHits counts, for each of n queries, the hits its answers held.
func queryHits(answers []answer, n int, hits []Hit) []int {
	found := make([]map[string]bool, n)
	for _, a := range answers {
		if found[a.query] == nil {
			found[a.query] = map[string]bool{}
		}
		for _, r := range a.hits {
			found[a.query][r.ID] = true
		}
	}
	counts := make([]int, n)
	for i := range counts {
		for _, h := range hits {
			if found[i][h.ID] {
				counts[i]++
			}
		}
	}
	return counts
}

// adjust applies Engine.Adjust, asked once with every merged hit's id
// (sorted), after the floors on the server's score: hidden ones are
// dropped, each boost is added to its score, which MinScore then sees.
// The hits come best first, those drawn from the same fact as a better
// one collapsed into it (collapseSameFact). When Adjust answered, each
// carries its RankWithoutBoost: its place in the list returned without
// any boost (MinScore on the unboosted score, collapsed the same way), 0
// for a hit the boost lifted over MinScore or out from under a better
// hit of its fact.
func (e *Engine) adjust(best map[string]Hit, minScore float64) []Hit {
	type scored struct {
		hit  Hit
		base float64 // the score without the boost
	}
	var learned map[string]Adjustment
	if e.Adjust != nil && len(best) > 0 {
		learned = e.Adjust(slices.Sorted(maps.Keys(best)))
	}
	var all []scored
	for _, h := range best {
		base := h.Score
		if a := learned[h.ID]; a.Hidden {
			continue
		} else if b := round4(a.Boost); b != 0 {
			h.Boost, h.Score = b, round4(h.Score+b)
		}
		all = append(all, scored{h, base})
	}
	byScore := func(score func(scored) float64) func(a, b scored) int {
		return func(a, b scored) int {
			if c := cmp.Compare(score(b), score(a)); c != 0 {
				return c
			}
			return strings.Compare(a.hit.ID, b.hit.ID)
		}
	}
	var rankWithoutBoost map[string]int
	if learned != nil {
		slices.SortFunc(all, byScore(func(s scored) float64 { return s.base }))
		var plain []Hit
		for _, s := range all {
			if s.base >= minScore {
				plain = append(plain, s.hit)
			}
		}
		rankWithoutBoost = map[string]int{}
		for i, h := range collapseSameFact(plain) {
			rankWithoutBoost[h.ID] = i + 1
		}
	}
	slices.SortFunc(all, byScore(func(s scored) float64 { return s.hit.Score }))
	var hits []Hit
	for _, s := range all {
		if s.hit.Score >= minScore {
			s.hit.RankWithoutBoost = rankWithoutBoost[s.hit.ID]
			hits = append(hits, s.hit)
		}
	}
	return collapseSameFact(hits)
}

// round4 rounds v to 4 decimals; + 0 turns a negative zero into 0.
func round4(v float64) float64 { return math.Round(v*10000)/10000 + 0 }

type answer struct {
	scope string
	query int                   // its index in the queries asked
	hits  []hindsight.RecallHit // non-empty text only
	err   error
	ms    int
}

// meta sums the answers of one scope: ok unless a call failed, raw =
// results returned.
func meta(answers []answer, name string) ScopeMeta {
	m := ScopeMeta{OK: true}
	for _, a := range answers {
		if a.scope == name {
			m.Raw += len(a.hits)
			if a.err != nil {
				m.OK = false
			}
		}
	}
	return m
}

// afterCall, when set (tests), runs once each server call of a search has
// returned, with its scope's name: a test ends the search's context only
// after the calls it means to keep came back.
var afterCall func(scope string)

// sourceTokens: the source facts' budget, 0 none asked.
func (e *Engine) run(ctx context.Context, scopes []scope, queries, types []string, sourceTokens int, maxTokens int) []answer {
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	type job struct {
		scope scope
		query string
		index int
	}
	var jobs []job
	for _, s := range scopes {
		for i, text := range queries {
			if text = strings.TrimSpace(text); text != "" {
				jobs = append(jobs, job{s, text, i})
			}
		}
	}
	answers := make([]answer, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start := time.Now()
			req := hindsight.RecallRequest{Query: j.query, Types: types, Budget: "low", MaxTokens: maxTokens, SourceFacts: sourceTokens > 0, SourceFactsTokens: sourceTokens}
			if len(j.scope.tags) > 0 {
				req.Tags, req.TagsMatch = j.scope.tags, "any_strict"
			}
			got, err := e.Client.Recall(ctx, e.Bank, req)
			var hits []hindsight.RecallHit
			for _, h := range got {
				if strings.TrimSpace(h.Text) != "" {
					hits = append(hits, h)
				}
			}
			answers[i] = answer{scope: j.scope.name, query: j.index, hits: hits, err: err, ms: int(time.Since(start).Milliseconds())}
			if afterCall != nil {
				afterCall(j.scope.name)
			}
		}()
	}
	wg.Wait()
	return answers
}

// near: the current project, a transverse alias, or linked/asked/related.
func (e *Engine) near(q Query, project string) bool {
	return project == q.Current || contains(e.Transverse, project) || contains(q.Linked, project) || contains(q.Projects, project) || contains(q.Related, project)
}

func (e *Engine) hit(r hindsight.RecallHit, scope, current string) Hit {
	h := Hit{ID: r.ID, Text: strings.TrimSpace(r.Text), Project: ProjectOf(r.Tags), Type: r.Type, Scope: scope, Reranker: r.Scores.Reranker}
	h.Score = h.Reranker
	if h.Project != "" && h.Project == current {
		if e.Boost > 0 {
			h.Score += e.Boost
		} else {
			h.Score += ProjectBoost
		}
	}
	h.Score = float64(int(h.Score*10000+0.5)) / 10000
	at, mentioned := EventDate(hindsight.ServerTime(r.OccurredStart), r.SourceEventAt, hindsight.ServerTime(r.MentionedAt))
	if !at.IsZero() {
		now := e.now()
		h.Date, h.Mentioned, h.Age = at.In(now.Location()), mentioned, ageAt(at, now)
	}
	return h
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// KindsOf lists the kinds (the kind:<k> tags) found in the tags given, each
// once and sorted, and whether one is tagged source:subagent. A raw fact
// passes its own tags; an observation, its source facts'.
func KindsOf(tagSets ...[]string) (kinds []string, subagent bool) {
	for _, tags := range tagSets {
		for _, t := range tags {
			if k, ok := strings.CutPrefix(t, "kind:"); ok && k != "" && !contains(kinds, k) {
				kinds = append(kinds, k)
			}
			if t == "source:subagent" {
				subagent = true
			}
		}
	}
	sort.Strings(kinds)
	return kinds, subagent
}

// hitSource is a hit's source word (decision 0089). A raw fact's own tags
// are exact. An observation's own tags hold its scope and the source tags
// of some of its facts at most (the server merges them on update only), so
// only its facts decide: none asked, no word; none listed, or some a
// truncated answer left out, mixed (they may be notes).
func hitSource(r hindsight.RecallHit, asked bool) string {
	if r.Type != "observation" {
		return SourceOf(r.Tags)
	}
	switch {
	case !asked:
		return ""
	case len(r.SourceFactIDs) == 0 || r.SourceFactsMissing > 0:
		return "mixed"
	}
	return SourceOf(r.SourceTags)
}

// hitSources is every source word of a hit, as hitSource decides when it
// is known: a raw fact's own tags; an observation's facts, when they were
// asked for and all listed; nil otherwise, never a guess.
func hitSources(r hindsight.RecallHit, asked bool) []string {
	if r.Type != "observation" {
		return SourcesOf(r.Tags)
	}
	if !asked || len(r.SourceFactIDs) == 0 || r.SourceFactsMissing > 0 {
		return nil
	}
	return SourcesOf(r.SourceTags)
}

// hitKinds is a hit's kinds when they are known: a raw fact's own tags;
// an observation's facts, when they were asked for and all listed; nil
// otherwise, and when none carries a kind tag.
func hitKinds(r hindsight.RecallHit, asked bool) []string {
	var kinds []string
	switch {
	case r.Type != "observation":
		kinds, _ = KindsOf(r.Tags)
	case asked && len(r.SourceFactIDs) > 0 && r.SourceFactsMissing == 0:
		kinds, _ = KindsOf(r.SourceTags)
	}
	if len(kinds) == 0 {
		return nil
	}
	return kinds
}

// SourcesOf is every word SourceOf would read in the tags given, each once
// and sorted (session, note, subagent, import, other); nil when no tag
// says.
func SourcesOf(tagSets ...[]string) []string {
	var words []string
	for _, tags := range tagSets {
		for _, t := range tags {
			s, ok := strings.CutPrefix(t, "source:")
			if !ok {
				continue
			}
			w := sourceWords[s]
			if w == "" {
				w = "other"
			}
			if !contains(words, w) {
				words = append(words, w)
			}
		}
	}
	sort.Strings(words)
	return words
}

// sourceWords are the words of the source: tags the binary writes
// (decision 0089 P2): a conversation's facts are a session's.
var sourceWords = map[string]string{"chat": "session", "note": "note", "subagent": "subagent", "import": "import"}

// SourceOf is the one word for where a memory came from, from the source:
// tags found in the tags given (a raw fact passes its own, an observation
// its source facts' too): session, note, subagent, import, other for a
// source the binary does not write, mixed for two different ones, "" when
// no tag says.
func SourceOf(tagSets ...[]string) string {
	word := ""
	for _, tags := range tagSets {
		for _, t := range tags {
			s, ok := strings.CutPrefix(t, "source:")
			if !ok {
				continue
			}
			w := sourceWords[s]
			if w == "" {
				w = "other"
			}
			if word != "" && word != w {
				return "mixed"
			}
			word = w
		}
	}
	return word
}

// ProjectOf is the project tag of a memory, "" when it has none.
func ProjectOf(tags []string) string {
	for _, t := range tags {
		if p, ok := strings.CutPrefix(t, "project:"); ok {
			return p
		}
	}
	return ""
}

// EventDate is the date a memory is shown and ranked with (decision
// 0096 §7, docs/spec/decisions/0096-memory-over-time.md; §3's tie-break
// reads the same date, Hit.Date): its event date (own, the server's occurred_start); for an
// observation, the newest event date of its listed source facts when it is
// newer, since a repetition does not move it; else the mention date
// (mentioned_at), mention true. Zero when none is known.
func EventDate(own, newestSource, mentioned time.Time) (at time.Time, mention bool) {
	if newestSource.After(own) {
		own = newestSource
	}
	switch {
	case !own.IsZero():
		return own, false
	case !mentioned.IsZero():
		return mentioned, true
	}
	return time.Time{}, false
}

// DateLabel is how a memory's date reads wherever it is shown (decision
// 0096 §7): "2026-11-30, 8d ago", "mentioned 2026-11-30, 8d ago" for a
// mention date, the day in now's zone (the reading machine's); a date
// ahead, a plan's, has no age; "" for no date, never 0001-01-01.
func DateLabel(at time.Time, mentioned bool, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	return dateLabel(at.In(now.Location()), ageAt(at, now), mentioned)
}

// DateLabel is the hit's date as DateLabel reads it at the search's time.
func (h Hit) DateLabel() string {
	if h.Date.IsZero() {
		return ""
	}
	return dateLabel(h.Date, h.Age, h.Mentioned)
}

func dateLabel(local time.Time, age string, mentioned bool) string {
	s := local.Format("2006-01-02")
	if age != "" {
		s += ", " + age + " ago"
	}
	if mentioned {
		s = "mentioned " + s
	}
	return s
}

// ageAt is Age from at to now; "" for a date more than an hour ahead (a
// planned date; a clock a little ahead reads 0m).
func ageAt(at, now time.Time) string {
	d := now.Sub(at)
	if d < -time.Hour {
		return ""
	}
	return Age(d)
}

// Age renders a duration as 5m, 3h, 4d, 2w, 5mo or 1y.
func Age(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", max(0, int(d.Minutes())))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 14*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dw", int(d.Hours()/24/7))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy", int(d.Hours()/24/365))
}

func projectTags(projects []string) []string {
	tags := make([]string, len(projects))
	for i, p := range projects {
		tags[i] = "project:" + p
	}
	return tags
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
