package recall

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// obs is one observation of a recall answer: its id, project, reranker
// score, event date ("" none) and the kinds of its one source fact (nil:
// a fact without kind tag; "?" : a fact the answer left out, kinds
// unknown).
type obs struct {
	id, project string
	score       float64
	date        string
	kinds       []string
}

// recallAnswer renders specs as a recall answer with their source facts.
func recallAnswer(specs ...obs) string {
	var results, facts []string
	for _, s := range specs {
		date := ""
		if s.date != "" {
			date = fmt.Sprintf(`,"occurred_start":"%sT10:00:00Z"`, s.date)
		}
		fact := "f-" + s.id
		results = append(results, fmt.Sprintf(`{"id":%q,"text":"memory %s","type":"observation","tags":["project:%s"]%s,"source_fact_ids":[%q],"scores":{"reranker":%v}}`,
			s.id, s.id, s.project, date, fact, s.score))
		if len(s.kinds) == 1 && s.kinds[0] == "?" {
			continue
		}
		var tags []string
		for _, k := range s.kinds {
			tags = append(tags, fmt.Sprintf(`"kind:%s"`, k))
		}
		facts = append(facts, fmt.Sprintf(`%q:{"tags":[%s]}`, fact, strings.Join(tags, ",")))
	}
	truncated := strings.Contains(fmt.Sprint(specs), "?")
	return fmt.Sprintf(`{"results":[%s],"source_facts":{%s},"source_facts_truncated":%v}`, strings.Join(results, ","), strings.Join(facts, ","), truncated)
}

// ranked searches specs with the date tie-break margin given, from the
// project "p", as the prompt recall asks (source facts' tags).
func ranked(t *testing.T, margin float64, q Query, specs ...obs) Result {
	t.Helper()
	var bodies []string
	eng := kindsEngine(t, recallAnswer(specs...), `{"results":[]}`, &bodies)
	eng.DateTiebreak = margin
	q.Queries, q.Current, q.Provenance = []string{"q"}, "p", true
	return eng.Search(context.Background(), q)
}

// Two hits within the margin rank newer first; two outside it keep the
// reranker's order, whatever their dates.
func TestTiebreakOrdersNearTiesByDate(t *testing.T) {
	within := ranked(t, 0.01, Query{}, obs{"old", "x", 0.995, "2026-10-01", nil}, obs{"new", "x", 0.989, "2026-12-01", nil})
	if got := hitIDs(within.Hits); got != "new,old" {
		t.Errorf("within the margin: %s, want new,old", got)
	}
	outside := ranked(t, 0.01, Query{}, obs{"old", "x", 0.995, "2026-10-01", nil}, obs{"new", "x", 0.984, "2026-12-01", nil})
	if got := hitIDs(outside.Hits); got != "old,new" {
		t.Errorf("outside the margin: %s, want old,new", got)
	}
	// The scores shown stay the real ones.
	if within.Hits[0].Score != 0.989 || within.Hits[1].Score != 0.995 {
		t.Errorf("scores %v, %v: want the real 0.989, 0.995", within.Hits[0].Score, within.Hits[1].Score)
	}
	if within.Moved != 2 || outside.Moved != 0 {
		t.Errorf("moved %d within, %d outside: want 2, 0", within.Moved, outside.Moved)
	}
}

// A date ahead (a plan's planned date) counts as the search's time: it
// is no newer than another date ahead, nor than a memory dated now, so
// the reranker's order holds between them. The tests' clock reads
// 2026-10-24 09:00; obs dates are at 10:00Z.
func TestTiebreakCountsADateAheadAsNow(t *testing.T) {
	plans := ranked(t, 0.01, Query{}, obs{"soon", "x", 0.995, "2026-11-01", nil}, obs{"later", "x", 0.989, "2027-03-01", nil})
	if got := hitIDs(plans.Hits); got != "soon,later" || plans.Moved != 0 {
		t.Errorf("two plans ahead: %s moved %d, want soon,later moved 0", got, plans.Moved)
	}
	// a memory dated exactly now, ahead on the reranker, and a plan dated
	// ahead within the margin: equal dates once the plan counts as now
	var bodies []string
	eng := kindsEngine(t, recallAnswer(obs{"said", "x", 0.995, "2026-10-24", nil}, obs{"plan", "x", 0.989, "2027-03-01", nil}), `{"results":[]}`, &bodies)
	eng.DateTiebreak = 0.01
	eng.Now = func() time.Time { return time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC) }
	today := eng.Search(context.Background(), Query{Queries: []string{"q"}, Current: "p", Provenance: true})
	if got := hitIDs(today.Hits); got != "said,plan" || today.Moved != 0 {
		t.Errorf("a memory of now and a plan ahead: %s moved %d, want said,plan moved 0", got, today.Moved)
	}
}

// A group is measured from its first hit, not chained: a hit within the
// margin of the second but not of the first opens a group of its own.
func TestTiebreakGroupsFromTheFirstHit(t *testing.T) {
	res := ranked(t, 0.01, Query{},
		obs{"a", "x", 0.990, "2026-10-01", nil}, obs{"b", "x", 0.982, "2026-11-01", nil}, obs{"c", "x", 0.975, "2026-12-01", nil})
	if got := hitIDs(res.Hits); got != "b,a,c" {
		t.Errorf("%s, want b,a,c", got)
	}
}

// The boosts are added to the slot scores: a boost that wins without the
// tie-break still wins, the current project's or a learned one.
func TestTiebreakNeverOutranksTheBoosts(t *testing.T) {
	res := ranked(t, 0.01, Query{}, obs{"mine", "p", 0.990, "2026-10-01", nil}, obs{"theirs", "x", 0.995, "2026-12-01", nil})
	if got := hitIDs(res.Hits); got != "mine,theirs" {
		t.Errorf("project boost: %s, want mine,theirs", got)
	}
	// Without the boost (another current project) it loses: the boost is
	// what makes it win.
	var other []string
	unboosted := kindsEngine(t, recallAnswer(obs{"mine", "p", 0.990, "2026-10-01", nil}, obs{"theirs", "x", 0.995, "2026-12-01", nil}), `{"results":[]}`, &other)
	unboosted.DateTiebreak = 0.01
	if got := hitIDs(unboosted.Search(context.Background(), Query{Queries: []string{"q"}, Current: "elsewhere", Provenance: true}).Hits); got != "theirs,mine" {
		t.Errorf("without the project boost: %s, want theirs,mine", got)
	}
	var bodies []string
	eng := kindsEngine(t, recallAnswer(obs{"old", "x", 0.995, "2026-10-01", nil}, obs{"new", "x", 0.990, "2026-12-01", nil}), `{"results":[]}`, &bodies)
	eng.DateTiebreak = 0.01
	eng.Adjust = adjust(map[string]float64{"old": 0.03})
	res = eng.Search(context.Background(), Query{Queries: []string{"q"}, Current: "p", Provenance: true})
	if got := hitIDs(res.Hits); got != "old,new" {
		t.Errorf("learned boost: %s, want old,new", got)
	}
	// Without its boost the old one ranks second: the same grouping.
	if res.Hits[0].RankWithoutBoost != 2 || res.Hits[1].RankWithoutBoost != 1 {
		t.Errorf("rank without boost %d, %d: want 2, 1", res.Hits[0].RankWithoutBoost, res.Hits[1].RankWithoutBoost)
	}
}

// Slots, not a lift: within a group the date decides the order, and the
// members take the group's own scores in that order (the newest the best
// one). A hit outside the group with a learned boost smaller than the gap
// to the group's best still passes the member that now holds the group's
// lower score: the group lifts nobody.
func TestTiebreakRanksBySlot(t *testing.T) {
	var bodies []string
	eng := kindsEngine(t, recallAnswer(
		obs{"old", "x", 0.99, "2026-10-01", nil}, obs{"new", "x", 0.975, "2026-12-01", nil}, obs{"boosted", "x", 0.95, "2026-09-01", nil}), `{"results":[]}`, &bodies)
	eng.DateTiebreak = 0.03
	eng.Adjust = adjust(map[string]float64{"boosted": 0.03})
	res := eng.Search(context.Background(), Query{Queries: []string{"q"}, Current: "p", Provenance: true})
	if got := hitIDs(res.Hits); got != "new,boosted,old" {
		t.Errorf("%s, want new,boosted,old", got)
	}
	// Without its boost the outside hit ranks last, the group in date
	// order.
	if got := []int{res.Hits[0].RankWithoutBoost, res.Hits[1].RankWithoutBoost, res.Hits[2].RankWithoutBoost}; got[0] != 1 || got[1] != 3 || got[2] != 2 {
		t.Errorf("rank without boost %v, want [1 3 2]", got)
	}
}

// Within a group: the newer date first, no date counting oldest, then
// the id.
func TestTiebreakUndatedCountsOldestThenID(t *testing.T) {
	res := ranked(t, 0.01, Query{},
		obs{"b-undated", "x", 0.99, "", nil}, obs{"a-undated", "x", 0.99, "", nil}, obs{"dated", "x", 0.985, "2020-01-01", nil})
	if got := hitIDs(res.Hits); got != "dated,a-undated,b-undated" {
		t.Errorf("%s, want dated,a-undated,b-undated", got)
	}
}

// Equal dates keep the reranker's order within a group, not the ids'.
func TestTiebreakEqualDatesKeepTheRerankersOrder(t *testing.T) {
	res := ranked(t, 0.01, Query{}, obs{"a", "x", 0.985, "2026-11-01", nil}, obs{"b", "x", 0.99, "2026-11-01", nil})
	if got := hitIDs(res.Hits); got != "b,a" || res.Moved != 0 {
		t.Errorf("%s moved %d, want b,a moved 0", got, res.Moved)
	}
}

// The floors see the real scores: a hit grouped with a better one is
// still refused under MinScore.
func TestTiebreakFloorsSeeRealScores(t *testing.T) {
	res := ranked(t, 0.01, Query{MinScore: 0.99}, obs{"old", "x", 0.995, "2026-10-01", nil}, obs{"new", "x", 0.989, "2026-12-01", nil})
	if got := hitIDs(res.Hits); got != "old" {
		t.Errorf("%s, want old alone", got)
	}
}

// Margin 0 is today's ranking: score, then id, whatever the dates.
func TestTiebreakZeroIsOff(t *testing.T) {
	res := ranked(t, 0, Query{}, obs{"b", "x", 0.99, "2026-12-01", nil}, obs{"a", "x", 0.99, "2026-10-01", nil}, obs{"c", "x", 0.995, "2026-09-01", nil})
	if got := hitIDs(res.Hits); got != "c,a,b" || res.Moved != 0 {
		t.Errorf("%s moved %d, want c,a,b moved 0", got, res.Moved)
	}
}

// A hit whose every known kind is skipped never comes back, and its place
// goes to the next hit; a hit mixing a skipped kind with another, one of
// unknown kinds, and one with no kind tag are kept. Without SkipKinds
// (searches) the same hit comes back.
func TestSkipKindsDropsOnlyHitsOfSkippedKindsOnly(t *testing.T) {
	specs := []obs{
		{"state-only", "p", 0.99, "", []string{"state"}},
		{"mixed", "p", 0.98, "", []string{"lesson", "state"}},
		{"unknown", "p", 0.97, "", []string{"?"}},
		{"untagged", "p", 0.96, "", nil},
		{"decision", "p", 0.95, "", []string{"decision"}},
	}
	res := ranked(t, 0, Query{SkipKinds: []string{"state"}, Limit: 4}, specs...)
	if got := hitIDs(res.Hits); got != "mixed,unknown,untagged,decision" {
		t.Errorf("skipping state: %s", got)
	}
	if res.Skipped != 1 {
		t.Errorf("skipped %d, want 1", res.Skipped)
	}
	res = ranked(t, 0, Query{Limit: 4}, specs...)
	if got := hitIDs(res.Hits); got != "state-only,mixed,unknown,untagged" || res.Skipped != 0 {
		t.Errorf("no skip: %s, skipped %d", got, res.Skipped)
	}
	// The list decides, not a kind written in the code: skipping
	// lessons too drops the mixed one.
	res = ranked(t, 0, Query{SkipKinds: []string{"state", "lesson"}}, specs...)
	if got := hitIDs(res.Hits); got != "unknown,untagged,decision" || res.Skipped != 2 {
		t.Errorf("skipping state and lesson: %s, skipped %d", got, res.Skipped)
	}
	// A skipped hit takes no part in the same-fact collapse either: the
	// next hit of its fact keeps its place.
	shared := `{"results":[
		{"id":"s","text":"PR merged.","type":"observation","tags":["project:p"],"source_fact_ids":["f1"],"scores":{"reranker":0.9}},
		{"id":"d","text":"Why it merged.","type":"observation","tags":["project:p"],"source_fact_ids":["f1","f2"],"scores":{"reranker":0.8}}],
		"source_facts":{"f1":{"tags":["kind:state"]},"f2":{"tags":["kind:decision"]}},"source_facts_truncated":false}`
	var bodies []string
	got := kindsEngine(t, shared, `{"results":[]}`, &bodies).Search(context.Background(), Query{Queries: []string{"q"}, Current: "p", Provenance: true, SkipKinds: []string{"state"}})
	if len(got.Hits) != 1 || got.Hits[0].ID != "d" || len(got.Hits[0].SameFact) != 0 {
		t.Errorf("collapse with a skipped hit: %+v", got.Hits)
	}
}

// The counts reach the JSON only when a rule did something, so a search
// with the rules off prints what it printed before.
func TestRuleCountsAreOmittedWhenZero(t *testing.T) {
	res := ranked(t, 0, Query{}, obs{"a", "x", 0.9, "", nil})
	js, _ := json.Marshal(res)
	if strings.Contains(string(js), "moved") || strings.Contains(string(js), "skipped") {
		t.Errorf("counts in the output with nothing moved or skipped: %s", js)
	}
}
