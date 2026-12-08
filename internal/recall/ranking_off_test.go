package recall

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files")

// offObservations is a recall answer where every rule of the ranking has
// something to do: near-ties of different dates, a current-project hit, an
// undated one, a state-only memory, a mixed one, one of unknown kinds,
// two hits of one fact and a raw-looking tie on equal scores.
const offObservations = `{"results":[
	{"id":"old-pin","text":"backsight pins Hindsight 1.1.0.","type":"observation","tags":["project:backsight"],"occurred_start":"2026-10-10T10:00:00Z","mentioned_at":"2026-10-10T10:00:00Z","source_fact_ids":["f1"],"scores":{"reranker":0.9952,"final":0.97}},
	{"id":"new-pin","text":"backsight pins Hindsight 1.3.1, moved from 1.2.0.","type":"observation","tags":["project:backsight"],"occurred_start":"2026-12-01T10:00:00Z","mentioned_at":"2026-12-01T10:00:00Z","source_fact_ids":["f2"],"scores":{"reranker":0.9911,"final":1.03}},
	{"id":"merged","text":"PR 412 merged as commit abc123.","type":"observation","tags":["project:backsight"],"occurred_start":"2026-12-02T10:00:00Z","source_fact_ids":["f3"],"scores":{"reranker":0.9905,"final":1.0}},
	{"id":"mixed","text":"The pin moved because 1.2.0 kept stale text; merged in PR 414.","type":"observation","tags":["project:backsight"],"occurred_start":"2026-11-20T10:00:00Z","source_fact_ids":["f4","f5"],"scores":{"reranker":0.95,"final":0.96}},
	{"id":"other","text":"infra pins Postgres 16.","type":"observation","tags":["project:infra"],"occurred_start":"2026-12-05T10:00:00Z","source_fact_ids":["f6"],"scores":{"reranker":0.993,"final":1.0}},
	{"id":"facet","text":"The pin is checked by a release test.","type":"observation","tags":["project:backsight"],"mentioned_at":"2026-11-01T10:00:00Z","source_fact_ids":["f2"],"scores":{"reranker":0.9,"final":0.9}},
	{"id":"undated","text":"Deploys use the blue pool.","type":"observation","tags":["project:backsight"],"source_fact_ids":["f7"],"scores":{"reranker":0.9,"final":0.9}},
	{"id":"cut","text":"Its facts were cut.","type":"observation","tags":["project:backsight"],"occurred_start":"2026-11-25T10:00:00Z","source_fact_ids":["f9"],"scores":{"reranker":0.85,"final":0.85}}],
	"source_facts":{
		"f1":{"tags":["kind:decision","source:chat"],"occurred_start":"2026-10-10T10:00:00Z"},
		"f2":{"tags":["kind:decision","source:note"],"occurred_start":"2026-12-01T10:00:00Z"},
		"f3":{"tags":["kind:state","source:chat"],"occurred_start":"2026-12-02T10:00:00Z"},
		"f4":{"tags":["kind:state","source:chat"]},
		"f5":{"tags":["kind:lesson","source:chat"]},
		"f6":{"tags":["kind:convention","source:chat"]},
		"f7":{"tags":["kind:convention","source:chat"]}},
	"source_facts_truncated":false}`

// The recall output of every path with the date tie-break and the kind
// rule switched off: byte for byte what the ranking gave before either
// existed (testdata/ranking-off.golden, recorded before they were
// written). -update rewrites it.
func TestRankingOffIsByteIdentical(t *testing.T) {
	run := func(margin float64, skip []string) []byte {
		var out []byte
		for _, c := range []struct {
			name string
			q    Query
		}{
			{"prompt", Query{Provenance: true, MinReranker: 0.5, Limit: 20, SkipKinds: skip}},
			{"search", Query{Kinds: true, MinScore: 0.3, Limit: 10}},
			{"store", Query{MinScore: 0.8, Limit: 2}},
		} {
			var bodies []string
			eng := kindsEngine(t, offObservations, `{"results":[]}`, &bodies)
			eng.Now = func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }
			eng.Adjust = adjust(map[string]float64{"facet": 0.02, "undated": -0.01}, "nothing-hidden")
			eng.DateTiebreak = margin
			c.q.Queries, c.q.Current = []string{"which hindsight version is pinned"}, "backsight"
			res := eng.Search(context.Background(), c.q)
			for name, m := range res.Scopes {
				m.MS = 0 // how long a call took is no part of the ranking
				res.Scopes[name] = m
			}
			js, err := json.MarshalIndent(res, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			out = append(append(append(out, c.name+"\n"...), js...), '\n')
		}
		return out
	}
	out := run(0, []string{})
	// The fixture gives both rules something to do: switched on, the
	// output differs.
	if on := run(0.01, []string{"state"}); string(on) == string(out) {
		t.Fatal("the rules switched on left the output as it was: the fixture tests nothing")
	}
	golden := filepath.Join("testdata", "ranking-off.golden")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(want) {
		t.Errorf("recall output with the keys off changed:\n%s\nwant:\n%s", out, want)
	}
}
