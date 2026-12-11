package stats

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// rows is n sessions of arm, used of them using their briefing.
func rows(arm string, n, used int) []BriefingRow {
	var out []BriefingRow
	for i := range n {
		r := BriefingRow{Session: fmt.Sprintf("%s-%d", arm, i), Source: "observations", Arm: arm, Items: 5, Turns: 4, Used: 1}
		if i < used {
			r.UsedIDs = []string{"m1"}
		}
		out = append(out, r)
	}
	return out
}

func armsOf(mn, mu, rn, ru int) BriefingReport {
	return Briefings(append(rows(ArmModel, mn, mu), rows(ArmRecent, rn, ru)...), time.Time{}, time.Time{})
}

// Decision 0100 §6: the model page is ahead only by at least the smallest
// difference the counts can detect, and only when it is ahead at all;
// each arm's own count weighs in it (arms of 100 and 400 detect less than
// two of 100, more than two of 400).
func TestBriefingComparisonFollowsTheRule(t *testing.T) {
	for _, c := range []struct {
		name             string
		mn, mu, rn, ru   int
		diff, detectable float64
		ahead            bool
	}{
		{"clear", 100, 30, 100, 10, 0.20, 0.1585, true},
		{"ahead, by too little to detect", 100, 20, 100, 10, 0.10, 0.1415, false},
		{"recent ahead", 100, 10, 100, 30, -0.20, 0.1585, false},
		{"level", 100, 10, 100, 10, 0, 0.1189, false},
		{"unequal arms", 100, 30, 400, 40, 0.20, 0.1087, true},
		{"unequal arms, the other way", 400, 120, 100, 10, 0.20, 0.1374, true},
	} {
		r := armsOf(c.mn, c.mu, c.rn, c.ru)
		cmp := r.Comparison
		if cmp == nil || r.TooEarly != nil || math.Abs(cmp.Difference-c.diff) > 1e-9 || math.Abs(cmp.Detectable-c.detectable) > 5e-4 || cmp.ModelAhead != c.ahead {
			t.Errorf("%s: %+v, too early %+v, want difference %.4f detectable %.4f ahead %v", c.name, cmp, r.TooEarly, c.diff, c.detectable, c.ahead)
		}
	}
}

// No ruling on too little data: under 100 sessions in an arm, or under 10
// that used their briefing or 10 that did not, both arms together, there
// is no difference and no detectable one, only what is still needed.
func TestBriefingComparisonWaitsForEnoughData(t *testing.T) {
	for _, c := range []struct {
		name           string
		mn, mu, rn, ru int
		want           *BriefingTooEarly
	}{
		{"nothing", 0, 0, 0, 0, &BriefingTooEarly{ModelSessions: 100, RecentSessions: 100, Used: 10, Unused: 10}},
		{"one session each, 100 points apart", 1, 1, 1, 0, &BriefingTooEarly{ModelSessions: 99, RecentSessions: 99, Used: 9, Unused: 9}},
		{"model one short", 99, 30, 100, 10, &BriefingTooEarly{ModelSessions: 1}},
		{"recent one short", 100, 30, 99, 10, &BriefingTooEarly{RecentSessions: 1}},
		{"nine used", 100, 9, 100, 0, &BriefingTooEarly{Used: 1}},
		{"nine not used", 100, 91, 100, 100, &BriefingTooEarly{Unused: 1}},
		{"nobody used it", 500, 0, 500, 0, &BriefingTooEarly{Used: 10}},
		{"ten used, one arm", 100, 10, 100, 0, nil},
		{"ten not used", 100, 90, 100, 100, nil},
	} {
		r := armsOf(c.mn, c.mu, c.rn, c.ru)
		if !reflect.DeepEqual(r.TooEarly, c.want) || (r.Comparison == nil) != (c.want != nil) {
			t.Errorf("%s: too early %+v, comparison %+v; want too early %+v", c.name, r.TooEarly, r.Comparison, c.want)
		}
	}
}

// A page arm whose project had no page yet stays in its arm, served the
// list or nothing, and an empty briefing counts as not used in both arms:
// leaving out the empty ones of one arm only would compare different
// projects. Here the page gives nothing more than the list: no difference.
func TestEveryDrawnSessionIsCompared(t *testing.T) {
	var in []BriefingRow
	for i := range 100 {
		m := BriefingRow{Session: fmt.Sprintf("m%d", i), Arm: ArmModel, Turns: 1}
		r := BriefingRow{Session: fmt.Sprintf("r%d", i), Arm: ArmRecent, Turns: 1}
		switch {
		case i < 40: // a project with nothing to list: a page all the same for half of them
			m.Source, r.Source = "empty", "empty"
			if i < 20 {
				m.Source, m.Page = "model", true
			}
		case i < 60: // a page arm served the list, no page existing yet
			m.Source, r.Source = "observations", "observations"
			m.UsedIDs, r.UsedIDs = []string{"o1"}, []string{"o1"}
		default:
			m.Source, m.Page, r.Source = "model", true, "observations"
		}
		in = append(in, m, r)
	}
	rep := Briefings(in, time.Time{}, time.Time{})
	m, r := rep.Arms[0], rep.Arms[1]
	if m.Sessions != 100 || m.Used != 20 || m.UsedShare != 0.2 || m.Pages != 60 || m.Empty != 20 {
		t.Errorf("page arm %+v", m)
	}
	if r.Sessions != 100 || r.Used != 20 || r.UsedShare != 0.2 || r.Pages != 0 || r.Empty != 40 {
		t.Errorf("list arm %+v", r)
	}
	if c := rep.Comparison; c == nil || c.Difference != 0 || c.ModelAhead {
		t.Errorf("comparison %+v, want no difference", c)
	}
}

// A session nobody typed in (opened and closed at once) could use
// nothing: it is left out of every figure, in both arms by the same rule,
// and counted apart. Compared, it would only bring the shares down and
// hide a difference; counted toward the least data, it would let the rule
// be read too early.
func TestSessionsWithoutAPromptAreLeftOut(t *testing.T) {
	silent := func(arm string, n int) []BriefingRow {
		var out []BriefingRow
		for i := range n {
			out = append(out, BriefingRow{Session: fmt.Sprintf("%s-silent-%d", arm, i), Arm: arm, Source: "model", Page: true, Items: 3, InForce: "cut"})
		}
		return out
	}
	in := append(rows(ArmModel, 100, 30), rows(ArmRecent, 100, 10)...)
	want := Briefings(in, time.Time{}, time.Time{})
	in = append(append(append(in, silent(ArmModel, 60)...), silent(ArmRecent, 40)...), silent("", 5)...)
	got := Briefings(in, time.Time{}, time.Time{})
	if len(got.Arms) != 3 || got.Arms[0].NoPrompt != 60 || got.Arms[1].NoPrompt != 40 || got.Arms[2].NoPrompt != 5 || got.Arms[2].Sessions != 0 {
		t.Fatalf("arms %+v", got.Arms)
	}
	for i := range want.Arms {
		a := got.Arms[i]
		a.NoPrompt = 0
		if !reflect.DeepEqual(a, want.Arms[i]) {
			t.Errorf("with silent sessions %+v, without %+v", a, want.Arms[i])
		}
	}
	if !reflect.DeepEqual(got.Comparison, want.Comparison) {
		t.Errorf("comparison %+v, want %+v", got.Comparison, want.Comparison)
	}
	early := Briefings(append(append(rows(ArmModel, 99, 30), silent(ArmModel, 50)...), rows(ArmRecent, 100, 10)...), time.Time{}, time.Time{})
	if early.TooEarly == nil || early.TooEarly.ModelSessions != 1 {
		t.Errorf("too early %+v, want one more session with the page", early.TooEarly)
	}
}

// What each arm's sessions did; sessions outside the A/B are an arm of
// their own, absent when there are none.
func TestBriefingsCountTheArms(t *testing.T) {
	in := []BriefingRow{
		{Session: "a", Arm: ArmModel, Source: "model", Page: true, PageCredited: true, Items: 3, Turns: 4, Used: 2, FirstSearched: true, InForce: "cut"},
		{Session: "b", Arm: ArmModel, Source: "empty", Turns: 2},
		{Session: "c", Arm: ArmModel, Source: "model", Page: true, Items: 3, UsedIDs: []string{"o1", "o2"}, Turns: 6, Used: 3, InForce: "dropped"},
		{Session: "d", Arm: "", Source: "model", Page: true, Turns: 1},
	}
	r := Briefings(in, time.Time{}, time.Time{})
	if len(r.Arms) != 3 || r.Arms[0].Arm != ArmModel || r.Arms[1].Arm != ArmRecent || r.Arms[2].Arm != ArmOutside {
		t.Fatalf("arms %+v", r.Arms)
	}
	m := r.Arms[0]
	if m.Sessions != 3 || m.Empty != 1 || m.Used != 2 || m.UsedShare != 2.0/3 || m.Pages != 2 || m.PagesCredited != 1 || m.Items != 6 || m.ItemsUsed != 2 ||
		m.Turns != 12 || m.MemoriesUsed != 5 || m.UsedPerTurn != 5.0/12 || m.FirstSearched != 1 || m.InForce["cut"] != 1 || m.InForce["dropped"] != 1 {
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
