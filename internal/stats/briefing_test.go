package stats

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// rows is n sessions of arm, used of them using their briefing.
func rows(arm string, n, used int) []BriefingRow {
	var out []BriefingRow
	for i := range n {
		r := BriefingRow{Session: arm + string(rune('a'+i%26)) + string(rune('a'+i/26)), Source: "observations", Arm: arm, Items: 5, Turns: 4, Used: 1}
		if i < used {
			r.UsedIDs = []string{"m1"}
		}
		out = append(out, r)
	}
	return out
}

// Decision 0100 §6: the model page is ahead only by at least the smallest
// difference the counts can detect, and only when it is ahead at all.
func TestBriefingComparisonFollowsTheRule(t *testing.T) {
	for _, c := range []struct {
		name             string
		mn, mu, rn, ru   int
		diff, detectable float64
		ahead            bool
	}{
		{"clear", 100, 30, 100, 10, 0.20, 0.1585, true},
		{"too few", 10, 3, 10, 1, 0.20, 0.5011, false},
		{"recent ahead", 100, 10, 100, 30, -0.20, 0.1585, false},
		{"nobody", 50, 0, 50, 0, 0, 0, false},
	} {
		r := Briefings(append(rows(ArmModel, c.mn, c.mu), rows(ArmRecent, c.rn, c.ru)...), time.Time{}, time.Time{})
		cmp := r.Comparison
		if cmp == nil || math.Abs(cmp.Difference-c.diff) > 1e-9 || math.Abs(cmp.Detectable-c.detectable) > 5e-4 || cmp.ModelAhead != c.ahead {
			t.Errorf("%s: %+v, want difference %.4f detectable %.4f ahead %v", c.name, cmp, c.diff, c.detectable, c.ahead)
		}
	}
}

// Empty briefings are counted but not compared; sessions outside the A/B
// are an arm of their own, absent when there are none; no comparison
// without a compared session in each arm.
func TestBriefingsCountTheArms(t *testing.T) {
	in := []BriefingRow{
		{Session: "a", Arm: ArmModel, Source: "model", Page: true, PageCredited: true, Items: 3, Turns: 4, Used: 2, FirstSearched: true, InForce: "cut"},
		{Session: "b", Arm: ArmModel, Source: "empty"},
		{Session: "c", Arm: ArmModel, Source: "model", Page: true, Items: 3, UsedIDs: []string{"o1", "o2"}, Turns: 6, Used: 3, InForce: "dropped"},
		{Session: "d", Arm: "", Source: "model", Page: true, Turns: 1},
	}
	r := Briefings(in, time.Time{}, time.Time{})
	if len(r.Arms) != 3 || r.Arms[0].Arm != ArmModel || r.Arms[1].Arm != ArmRecent || r.Arms[2].Arm != ArmOutside {
		t.Fatalf("arms %+v", r.Arms)
	}
	m := r.Arms[0]
	if m.Sessions != 3 || m.Compared != 2 || m.Used != 2 || m.UsedShare != 1 || m.Pages != 2 || m.PagesCredited != 1 || m.Items != 6 || m.ItemsUsed != 2 ||
		m.Turns != 10 || m.MemoriesUsed != 5 || m.UsedPerTurn != 0.5 || m.FirstSearched != 1 || m.InForce["cut"] != 1 || m.InForce["dropped"] != 1 {
		t.Errorf("model %+v", m)
	}
	if r.Comparison != nil || r.Arms[2].Sessions != 1 {
		t.Errorf("comparison %+v, outside %+v", r.Comparison, r.Arms[2])
	}
	if r := Briefings(nil, time.Time{}, time.Time{}); len(r.Arms) != 2 || r.Comparison != nil {
		t.Errorf("no session: %+v", r)
	}
}

// The reader keeps the briefing_outcome events of the window, each
// session once, and skips any other line.
func TestLoadBriefingOutcomes(t *testing.T) {
	dir := t.TempDir()
	lines := `{"ts":"2026-11-30T23:00:00Z","event":"briefing_outcome","session":"old","arm":"model","used_ids":[]}
{"ts":"2026-12-02T10:00:00Z","event":"briefing","session":"s1","source":"model"}
{"ts":"2026-12-02T12:00:00Z","event":"briefing_outcome","session":"s1","source":"model","arm":"model","page":true,"page_credited":true,"items":3,"used_ids":["o1"],"turns":5,"used":2,"first_searched":true,"in_force":"cut"}
{"ts":"2026-12-02T12:05:00Z","event":"briefing_outcome","session":"s1","arm":"recent","used_ids":[]}
not json "briefing_outcome"
{"ts":"2026-12-03T12:00:00Z","event":"briefing_outcome","session":"s2","source":"observations","arm":"recent","used_ids":[]}
`
	if err := os.WriteFile(filepath.Join(dir, "events-2026-12.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := LoadBriefingOutcomes(dir, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Session != "s1" || got[0].Arm != "model" || !got[0].PageCredited || got[0].Items != 3 || len(got[0].UsedIDs) != 1 ||
		got[0].Turns != 5 || got[0].Used != 2 || !got[0].FirstSearched || got[0].InForce != "cut" || got[1].Session != "s2" || got[1].Arm != "recent" {
		t.Errorf("rows %+v", got)
	}
}
