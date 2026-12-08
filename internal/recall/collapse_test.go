package recall

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// observations is a recall answer of observations, each "id:score:fact,fact"
// (no fact: listed without source_fact_ids), every fact resolved.
func observations(specs ...string) string {
	var results []string
	facts := map[string]bool{}
	for _, s := range specs {
		parts := strings.SplitN(s, ":", 3)
		ids := ""
		if parts[2] != "" {
			var quoted []string
			for _, f := range strings.Split(parts[2], ",") {
				quoted, facts[f] = append(quoted, fmt.Sprintf("%q", f)), true
			}
			ids = `,"source_fact_ids":[` + strings.Join(quoted, ",") + `]`
		}
		results = append(results, fmt.Sprintf(`{"id":%q,"text":"memory %s","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z"%s,"scores":{"reranker":%s}}`,
			parts[0], parts[0], ids, parts[1]))
	}
	var resolved []string
	for f := range facts {
		resolved = append(resolved, fmt.Sprintf(`%q:{"tags":["source:chat"]}`, f))
	}
	return `{"results":[` + strings.Join(results, ",") + `],"source_facts":{` + strings.Join(resolved, ",") + `},"source_facts_truncated":false}`
}

// sameFacts is each hit's id with the ids collapsed into it: "a(b+c),d".
func sameFacts(hits []Hit) string {
	var out []string
	for _, h := range hits {
		s := h.ID
		if len(h.SameFact) > 0 {
			s += "(" + strings.Join(h.SameFact, "+") + ")"
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// Three observations of one fact take one place: the best one carries the
// others' ids, best first, and the places they held go to the next
// distinct hits, within the limit. A hit sharing a fact only with a hit
// collapsed (not with the one shown) stays a place of its own.
func TestSearchCollapsesHitsFromTheSameFact(t *testing.T) {
	obs := observations("a1:0.90:f1,f2", "a2:0.85:f2", "a3:0.80:f1,f7", "c:0.75:f7", "b:0.70:f3", "d:0.65:f4", "e:0.60:f5")
	for _, q := range []Query{{Provenance: true}, {Kinds: true}} {
		q.Queries, q.Current, q.Limit = []string{"pg"}, "billing", 4
		var bodies []string
		res := kindsEngine(t, obs, `{"results":[]}`, &bodies).Search(context.Background(), q)
		if got := sameFacts(res.Hits); got != "a1(a2+a3),c,b,d" {
			t.Errorf("%+v: hits %s, want a1(a2+a3),c,b,d", q, got)
		}
		if len(res.QueryHits) != 1 || res.QueryHits[0] != 4 {
			t.Errorf("query hits %v: a collapsed hit is not returned", res.QueryHits)
		}
		raw, _ := json.Marshal(res.Hits[0])
		if !strings.Contains(string(raw), `"same_fact":["a2","a3"]`) {
			t.Errorf("JSON: %s", raw)
		}
	}
}

// Floors, hiding and the boost come first: a hit hidden on this machine,
// or that its boost sank under MinScore, takes no place and so collapses
// nothing into itself, and the hit a boost sank under another of its fact
// is the one collapsed.
func TestCollapseRunsAfterTheFloorsHidingAndBoost(t *testing.T) {
	obs := observations("hid:0.95:f2", "sunk:0.90:f3", "y1:0.80:f2", "y2:0.75:f2", "z:0.70:f3", "low:0.65:f1", "x1:0.50:f1", "under:0.45:f1")
	var bodies []string
	e := kindsEngine(t, obs, `{"results":[]}`, &bodies)
	e.Adjust = adjust(map[string]float64{"sunk": -0.6, "low": -0.2}, "hid")
	res := e.Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", MinScore: 0.4, MinReranker: 0.5, Provenance: true})
	// scores, current-project boost included: y1 .85, y2 .80, z .75,
	// x1 .55, low .70-.20 = .50, sunk .95-.60 = .35 (under MinScore),
	// under .50 (under MinReranker)
	if got := sameFacts(res.Hits); got != "y1(y2),z,x1(low)" {
		t.Errorf("hits %s, want y1(y2),z,x1(low)", got)
	}
}

// The rank without the boost is the place in the list returned without
// it, collapsed the same way: a hit that keeps its place keeps its rank.
func TestRankWithoutBoostCountsCollapsedPlaces(t *testing.T) {
	obs := observations("a1:0.90:f1", "a2:0.85:f1", "b:0.80:f2", "c:0.70:f3")
	var bodies []string
	e := kindsEngine(t, obs, `{"results":[]}`, &bodies)
	e.Adjust = adjust(map[string]float64{"c": 0.15})
	res := e.Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", MinScore: 0.4, Provenance: true})
	if got := sameFacts(res.Hits); got != "a1(a2),c,b" {
		t.Fatalf("hits %s", got)
	}
	var ranks []int
	for _, h := range res.Hits {
		ranks = append(ranks, h.RankWithoutBoost)
	}
	if fmt.Sprint(ranks) != "[1 3 2]" {
		t.Errorf("ranks without the boost %v, want [1 3 2]", ranks)
	}
}

// Nothing collapses when no source is shared, when the hits come without
// their facts, or when the search asked for none (the facts' ids alone
// are no fact the search read): the hits are those of before, and their
// JSON gains no field.
func TestNoSharedFactLeavesHitsAsBefore(t *testing.T) {
	for name, c := range map[string]struct {
		obs string
		q   Query
	}{
		"distinct facts": {observations("a:0.9:f1,f2", "b:0.8:f3", "c:0.7:f4"), Query{Provenance: true}},
		"no facts":       {observations("a:0.9:", "b:0.8:", "c:0.7:"), Query{Kinds: true}},
		"facts not read": {observations("a:0.9:f1", "b:0.8:f1", "c:0.7:f1"), Query{}},
	} {
		c.q.Queries, c.q.Current = []string{"pg"}, "billing"
		var bodies []string
		res := kindsEngine(t, c.obs, `{"results":[]}`, &bodies).Search(context.Background(), c.q)
		raw, _ := json.Marshal(res.Hits)
		if sameFacts(res.Hits) != "a,b,c" || strings.Contains(string(raw), "same_fact") {
			t.Errorf("%s: %s", name, raw)
		}
	}
}

// A raw fact has no source facts: two raw facts never collapse.
func TestRawFactsNeverCollapse(t *testing.T) {
	raw := `{"results":[{"id":"w1","text":"one","type":"world","tags":["project:billing"],"source_fact_ids":["f1"],"scores":{"reranker":0.9}},
		{"id":"w2","text":"two","type":"world","tags":["project:billing"],"source_fact_ids":["f1"],"scores":{"reranker":0.8}}]}`
	var bodies []string
	res := kindsEngine(t, `{"results":[]}`, raw, &bodies).Search(context.Background(), Query{Queries: []string{"pg"}, Current: "billing", Provenance: true})
	if sameFacts(res.Hits) != "w1,w2" {
		t.Errorf("hits %s", sameFacts(res.Hits))
	}
}
