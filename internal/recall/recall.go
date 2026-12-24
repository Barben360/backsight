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
	// DateTiebreak: hits whose reranker scores are within this of the
	// best hit of their group are ordered among themselves newer date
	// first, taking the group's scores in that order (decision 0096 §3,
	// recall.date_tiebreak); 0 is off: score, then id, as before.
	DateTiebreak float64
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
	// Shown: the ids of the memories the reader already holds. Their hits
	// take no place in Limit (cutNew).
	Shown map[string]bool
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
	// SkipKinds: a hit whose every known kind is in the list is left out,
	// its place going to the next hit (decision 0096 §3,
	// recall.prompt_skip_kinds): the recalls injected unasked (prompt,
	// failure). A hit of unknown kinds is kept. Needs Provenance or
	// Kinds for an observation's kinds to be known. Empty: nothing left out.
	SkipKinds []string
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
	// Group: the reranker score of the first hit of the group the date
	// tie-break put the hit in (Engine.DateTiebreak); 0 when it was
	// alone. Not part of any output.
	Group float64 `json:"-"`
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
	// CutWithoutBoost: how many hits the search would have returned without
	// the learned boosts; len(Hits) when Query.Shown is empty. Not part of
	// any output.
	CutWithoutBoost int `json:"-"`
	// TimedOut: a call failed because the search ran out of its own budget
	// (a server that accepted the connection and did not answer in time),
	// not because it was refused or the caller's context ended; another
	// scope may have answered.
	TimedOut bool `json:"timed_out,omitempty"`
	// Moved: the hits returned whose place the date tie-break changed
	// (Engine.DateTiebreak); Skipped: the hits SkipKinds left out that
	// the floors would have kept (telemetry).
	Moved   int `json:"moved,omitempty"`
	Skipped int `json:"skipped,omitempty"`
	// Below: the candidates the reranker floors cut (MinReranker, or
	// GlobalMinReranker for a project far from the current one) that the
	// search could have returned otherwise: not kept by another answer,
	// not hidden on this machine (Engine.Adjust, asked in the same call
	// as the hits), not of a kind SkipKinds leaves out. Each once at its
	// best score, best first, from the answers the search had anyway
	// (issue 401: what the floor cut, to tune it on evidence). None of
	// them is a hit. Not part of any output.
	Below []Candidate `json:"-"`
}

// Candidate is a memory a reranker floor cut: its id and the server's
// score.
type Candidate struct {
	ID       string
	Reranker float64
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
	below := map[string]Hit{} // cut by a floor, at its best reranker score
	cut := func(h Hit) {
		if prev, ok := below[h.ID]; !ok || h.Reranker > prev.Reranker {
			below[h.ID] = h
		}
	}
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
				cut(h)
				continue
			}
			if h.Reranker < q.MinReranker {
				cut(h)
				continue
			}
			if prev, ok := best[h.ID]; !ok || h.Score > prev.Score {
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
	maps.DeleteFunc(below, func(id string, _ Hit) bool { _, kept := best[id]; return kept })
	var plain []Hit
	res.Hits, plain, res.Below, res.Skipped = e.adjust(best, below, q)
	res.Hits = cutNew(res.Hits, q.Limit, q.Shown)
	res.CutWithoutBoost = len(res.Hits)
	if len(q.Shown) > 0 {
		res.CutWithoutBoost = len(cutNew(plain, q.Limit, q.Shown))
		// the places in that list, which drops repeats too
		place := map[string]int{}
		for i, h := range capRepeats(plain, q.Limit, q.Shown) {
			place[h.ID] = i + 1
		}
		for i, h := range res.Hits {
			res.Hits[i].RankWithoutBoost = place[h.ID]
		}
	}
	if e.DateTiebreak > 0 {
		res.Moved = moved(res.Hits)
	}
	res.QueryHits = queryHits(answers, len(q.Queries), res.Hits)
	return res
}

// cutNew is the head of hits (best first) a search returns: down to the
// limit-th hit that is not in shown, with at most limit of those that are
// (decision 0103); 0: no limit.
func cutNew(hits []Hit, limit int, shown map[string]bool) []Hit {
	if limit <= 0 {
		return hits
	}
	hits = capRepeats(hits, limit, shown)
	fresh := 0
	for i, h := range hits {
		if fresh == limit {
			return hits[:i]
		}
		if !shown[h.ID] {
			fresh++
		}
	}
	return hits
}

// capRepeats is hits without those in shown past the limit-th; 0: all.
func capRepeats(hits []Hit, limit int, shown map[string]bool) []Hit {
	if limit <= 0 || len(shown) == 0 {
		return hits
	}
	var out []Hit
	repeats := 0
	for _, h := range hits {
		if shown[h.ID] {
			if repeats == limit {
				continue
			}
			repeats++
		}
		out = append(out, h)
	}
	return out
}

// cutCandidates is the candidates of below the search could have
// returned: neither hidden (learned) nor of a kind q.SkipKinds leaves
// out; best score first, then by id.
func cutCandidates(below map[string]Hit, learned map[string]Adjustment, q Query) []Candidate {
	var out []Candidate
	for id, h := range below {
		if !learned[id].Hidden && !skipKind(h.ShownKinds, q.SkipKinds) {
			out = append(out, Candidate{ID: id, Reranker: h.Reranker})
		}
	}
	slices.SortFunc(out, func(a, b Candidate) int {
		if c := cmp.Compare(b.Reranker, a.Reranker); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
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
// and every cut candidate's of below (sorted), after the floors on the
// server's score (cut: see cutCandidates): hidden hits are dropped, each
// boost is added to its score, which q.MinScore then sees.
// The hits q.SkipKinds leaves out go next (skipped counts those the
// floor would have kept). The hits come best first (rankOrder), those
// drawn from the same fact as a better one collapsed into it
// (collapseSameFact). When Adjust answered, each carries its
// RankWithoutBoost: its place in the list returned without any boost
// (MinScore on the unboosted score, ranked and collapsed the same way),
// 0 for a hit the boost lifted over MinScore or out from under a better
// hit of its fact. That list is plain, nil when Adjust did not answer.
func (e *Engine) adjust(best, below map[string]Hit, q Query) (hits, plain []Hit, cut []Candidate, skipped int) {
	var learned map[string]Adjustment
	if e.Adjust != nil && len(best)+len(below) > 0 {
		// one call for the hits and the cut candidates (never both: a
		// candidate another answer kept is a hit), sorted
		ids := slices.AppendSeq(slices.Collect(maps.Keys(best)), maps.Keys(below))
		slices.Sort(ids)
		learned = e.Adjust(ids)
	}
	cut = cutCandidates(below, learned, q)
	var all []scoredHit
	for _, h := range best {
		base := h.Score
		if a := learned[h.ID]; a.Hidden {
			continue
		} else if b := round4(a.Boost); b != 0 {
			h.Boost, h.Score = b, round4(h.Score+b)
		}
		if skipKind(h.ShownKinds, q.SkipKinds) {
			if h.Score >= q.MinScore {
				skipped++
			}
			continue
		}
		all = append(all, scoredHit{hit: h, base: base, rank: h.Score, rankBase: base})
	}
	if e.DateTiebreak > 0 {
		e.group(all, q.Current)
	}
	var rankWithoutBoost map[string]int
	if learned != nil {
		slices.SortFunc(all, e.rankOrder(func(r scoredHit) float64 { return r.rankBase }, func(r scoredHit) float64 { return r.base }))
		for _, r := range all {
			if r.base >= q.MinScore {
				plain = append(plain, r.hit)
			}
		}
		plain = collapseSameFact(plain)
		rankWithoutBoost = map[string]int{}
		for i, h := range plain {
			rankWithoutBoost[h.ID] = i + 1
		}
	}
	slices.SortFunc(all, e.rankOrder(func(r scoredHit) float64 { return r.rank }, func(r scoredHit) float64 { return r.hit.Score }))
	for _, r := range all {
		if r.hit.Score >= q.MinScore {
			r.hit.RankWithoutBoost = rankWithoutBoost[r.hit.ID]
			hits = append(hits, r.hit)
		}
	}
	return collapseSameFact(hits), plain, cut, skipped
}

// scoredHit is a hit with the scores it ranks by: rank with the learned
// boost, rankBase without; its real scores (Score, base) unless the date
// tie-break is on (group: its slot's).
type scoredHit struct {
	hit            Hit
	base           float64 // the score without the learned boost
	rank, rankBase float64
}

// group is the date tie-break's grouping (decision 0096 §3): by reranker
// score, best first, the best hit not yet grouped opens a group, which
// every following hit within DateTiebreak of that first one joins. Within
// a group the newer date (none counts oldest), then the own score, then
// the id decide the order, and the members take the group's own reranker
// scores in that order, best first: slots, so the group lends no score
// and a hit outside it meets the same scores as without the tie-break.
// Each hit then ranks with its slot's score plus its own current-project
// and learned boosts, rounded as Score is. The floors still read the real
// scores.
func (e *Engine) group(all []scoredHit, current string) {
	now := e.now()
	slices.SortFunc(all, func(a, b scoredHit) int {
		if c := cmp.Compare(b.hit.Reranker, a.hit.Reranker); c != 0 {
			return c
		}
		return strings.Compare(a.hit.ID, b.hit.ID)
	})
	for start := 0; start < len(all); {
		lead := all[start].hit.Reranker
		end := start + 1
		// a hair under the margin still joins: 0.995 − 0.985 is not
		// 0.01 in floating point
		for end < len(all) && lead-all[end].hit.Reranker <= e.DateTiebreak+1e-9 {
			end++
		}
		members := all[start:end]
		slots := make([]float64, len(members)) // the group's scores, best first
		for i, r := range members {
			slots[i] = r.hit.Reranker
		}
		slices.SortFunc(members, func(a, b scoredHit) int {
			if c := tiebreakDate(b.hit, now).Compare(tiebreakDate(a.hit, now)); c != 0 {
				return c
			}
			if c := cmp.Compare(b.hit.Reranker, a.hit.Reranker); c != 0 {
				return c
			}
			return strings.Compare(a.hit.ID, b.hit.ID)
		})
		for i := range members {
			r := &members[i]
			if len(members) > 1 {
				r.hit.Group = lead
			}
			base := round4(slots[i] + e.projectBoost(r.hit.Project, current))
			r.rankBase, r.rank = base, base
			if r.hit.Boost != 0 {
				r.rank = round4(base + r.hit.Boost)
			}
		}
		start = end
	}
}

// rankOrder sorts best first by the score rank gives (with the date
// tie-break, a group's), then, with the tie-break, by the newer date (no
// date counts oldest) and by the hit's own score (own: equal dates keep
// the reranker's order), then by id.
func (e *Engine) rankOrder(rank, own func(scoredHit) float64) func(a, b scoredHit) int {
	now := e.now()
	return func(a, b scoredHit) int {
		if c := cmp.Compare(rank(b), rank(a)); c != 0 {
			return c
		}
		if e.DateTiebreak > 0 {
			if c := tiebreakDate(b.hit, now).Compare(tiebreakDate(a.hit, now)); c != 0 {
				return c
			}
			if c := cmp.Compare(own(b), own(a)); c != 0 {
				return c
			}
		}
		return strings.Compare(a.hit.ID, b.hit.ID)
	}
}

// tiebreakDate is the date the tie-break compares: the hit's, a date
// ahead (a plan's planned date) counting as now, so that a plan is no
// newer than what was said today; zero (none) stays the oldest.
func tiebreakDate(h Hit, now time.Time) time.Time {
	if h.Date.After(now) {
		return now
	}
	return h.Date
}

// moved counts the hits whose place differs from the one ranking them by
// score, then id, would give them: what the date tie-break moved.
func moved(hits []Hit) int {
	plain := slices.Clone(hits)
	slices.SortStableFunc(plain, func(a, b Hit) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	n := 0
	for i := range hits {
		if hits[i].ID != plain[i].ID {
			n++
		}
	}
	return n
}

// skipKind: every kind of a hit is in skip; false for a hit of unknown
// kinds (nil) and for an empty list.
func skipKind(kinds, skip []string) bool {
	if len(kinds) == 0 || len(skip) == 0 {
		return false
	}
	for _, k := range kinds {
		if !slices.Contains(skip, k) {
			return false
		}
	}
	return true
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
	h.Score = float64(int((h.Reranker+e.projectBoost(h.Project, current))*10000+0.5)) / 10000
	at, mentioned := EventDate(hindsight.ServerTime(r.OccurredStart), r.SourceEventAt, hindsight.ServerTime(r.MentionedAt))
	if !at.IsZero() {
		now := e.now()
		h.Date, h.Mentioned, h.Age = at.In(now.Location()), mentioned, ageAt(at, now)
	}
	return h
}

// projectBoost is what a hit of project gets for being the current
// project's: Engine.Boost, ProjectBoost when unset; 0 for another.
func (e *Engine) projectBoost(project, current string) float64 {
	switch {
	case project == "" || project != current:
		return 0
	case e.Boost > 0:
		return e.Boost
	}
	return ProjectBoost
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
// mention date, the day in now's zone (the reading machine's), a date at
// midnight UTC (a bare date) its own day; a date ahead, a plan's, has no
// age; "" for no date, never 0001-01-01.
func DateLabel(at time.Time, mentioned bool, now time.Time) string {
	word := ""
	if mentioned {
		word = "mentioned"
	}
	return DateLabelAs(at, word, now)
}

// DateLabelAs is DateLabel with the word before the date given: "" for an
// event date, "mentioned" for a mention date, "updated" for the time the
// server last wrote the memory (a listing's last resort).
func DateLabelAs(at time.Time, word string, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	return dateLabel(at.In(now.Location()), ageAt(at, now), word)
}

// DateLabel is the hit's date as DateLabel reads it at the search's time.
func (h Hit) DateLabel() string {
	if h.Date.IsZero() {
		return ""
	}
	word := ""
	if h.Mentioned {
		word = "mentioned"
	}
	return dateLabel(h.Date, h.Age, word)
}

func dateLabel(local time.Time, age, word string) string {
	if u := local.UTC(); u.Equal(u.Truncate(24 * time.Hour)) {
		// midnight UTC: a date without a time of day (the server keeps an
		// event extracted as a bare date so), its own day in every zone,
		// not the evening before west of UTC
		local = u
	}
	s := local.Format("2006-01-02")
	if age != "" {
		s += ", " + age + " ago"
	}
	if word != "" {
		s = word + " " + s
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
