package metrics

import (
	"reflect"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
)

// byKind is used.by_kind's breakdown, as a view reads it.
func byKind(t *testing.T, m Metric) map[string]kindCell {
	t.Helper()
	bk, ok := m.Extra["by_kind"].(map[string]kindCell)
	if !ok {
		t.Fatalf("by_kind = %#v", m.Extra["by_kind"])
	}
	return bk
}

// TestByKindCountsEachShowUnderEachOfItsKinds: a memory's first prompt or
// search show of the session counts once under each of its kinds (a
// memory both decision and state counts for both), credited when the
// session marks it used or confirmed at or after that show. A search show
// without kinds takes them from the session's recall line; a show whose
// kinds are unknown (none recorded, or not of the shape the binary
// writes) counts as unknown, never as a kind. The headline counts each
// show once, at ranks 1 to 8.
func TestByKindCountsEachShowUnderEachOfItsKinds(t *testing.T) {
	x := newFx(t, fxNow)
	at := hoursAgo(1)
	for _, s := range []string{"s1", "s2", "s3", "s4", "s5", "s6"} {
		x.turnEvent(at.Add(-time.Minute), s, "alpha")
	}
	// s1: mA, a state, shown on the prompt and credited; shown again by a
	// search, which does not count twice.
	x.sourced(at, "s1", fxTurn, "prompt", feedback.Item{ID: "mA", Rank: 1, Kinds: "state"})
	x.sourced(at.Add(time.Minute), "s1", "t2", "search", feedback.Item{ID: "mA", Rank: 1, Kinds: "state"})
	x.credit(at.Add(2*time.Minute), "s1", "", "alpha", "used", "mA")
	// s2: mB, both a decision and a state, not credited.
	x.sourced(at, "s2", fxTurn, "search", feedback.Item{ID: "mB", Rank: 2, Kinds: "decision+state"})
	// s3: mC at rank 9, its kinds on the recall line only, confirmed.
	x.recallLine(at.Add(-time.Second), "s3", fxTurn, feedback.Item{ID: "mC", Rank: 9, Kinds: "lesson"})
	x.sourced(at, "s3", fxTurn, "search", feedback.Item{ID: "mC", Rank: 9})
	x.credit(at.Add(time.Minute), "s3", "", "alpha", "confirmed", "mC")
	// s4: mD, no kinds anywhere, credited: unknown.
	x.sourced(at, "s4", fxTurn, "prompt", feedback.Item{ID: "mD", Rank: 1})
	x.credit(at.Add(time.Minute), "s4", "", "alpha", "used", "mD")
	// s5: mE, kinds not of the binary's shape (the index keeps other):
	// unknown, reported wrong.
	x.sourced(at, "s5", fxTurn, "prompt", feedback.Item{ID: "mE", Rank: 2, Kinds: "Not A Kind"})
	x.credit(at.Add(time.Minute), "s5", "", "alpha", "wrong", "mE")
	// s6: a briefing show, credited: not a recall's show.
	x.sourced(at, "s6", fxTurn, "briefing", feedback.Item{ID: "mF", Rank: 1, Kinds: "convention"})
	x.credit(at.Add(time.Minute), "s6", "", "alpha", "used", "mF")

	m := qualityOf(x, x.query(7))["used.by_kind"]
	// ranks 1 to 8: mA and mD credited, mB and mE not; mC is rank 9
	if num(m) != 2 || den(m) != 4 || !close4(val(m), 0.5) {
		t.Errorf("headline %d/%d = %v, want 2/4", num(m), den(m), val(m))
	}
	bk := byKind(t, m)
	want := map[string][2]string{
		"state":    {"1/2=0.5000", "1/2=0.5000"},
		"decision": {"0/1=0.0000", "0/1=0.0000"},
		"lesson":   {"1/1=1.0000", "0/0=nil"},
		"unknown":  {"1/2=0.5000", "1/2=0.5000"},
	}
	if len(bk) != len(want) {
		t.Errorf("kinds %v, want %v", bk, want)
	}
	for k, w := range want {
		if got := bk[k]; srcCell(got.All) != w[0] || srcCell(got.Top8) != w[1] {
			t.Errorf("%s: all %s, ranks 1-8 %s, want %s and %s", k, srcCell(got.All), srcCell(got.Top8), w[0], w[1])
		}
	}
	if a, ok := m.Extra["all_ranks"].(sourceStat); !ok || srcCell(a) != "3/5=0.6000" {
		t.Errorf("all ranks %#v, want 3/5", m.Extra["all_ranks"])
	}
}

// retiredKind journals a retirement (kind retire, hide, forget or unhide)
// of id in session s1 with the kinds given.
func (x *fx) retiredKind(at time.Time, kind, id, kinds string) {
	x.t.Helper()
	x.journal(feedback.Event{TS: at, Kind: kind, Session: "s1", IDs: []string{id}, Kinds: kinds})
}

// TestChurnByKindKeepsKindShowsAndCredits: each retirement (retire,
// hide or forget; not a restore) in the window counts under each kind of
// its memory: the kinds it recorded, else those of the memory's latest
// show or recall line carrying them, else unknown. Each carries the shows
// and the credits (used or confirmed) the memory had up to it, whatever
// the ledger forgot since.
func TestChurnByKindKeepsKindShowsAndCredits(t *testing.T) {
	x := newFx(t, fxNow)
	at := hoursAgo(5)
	x.turnEvent(at.Add(-time.Minute), "s1", "alpha")
	// mA: shown three times, credited once and reported wrong once, then
	// retired as a state; a show after the retirement does not count.
	for i := range 3 {
		x.sourced(at.Add(time.Duration(i)*time.Minute), "s1", fxTurn, "prompt", feedback.Item{ID: "mA", Rank: 1})
	}
	x.credit(at.Add(4*time.Minute), "s1", "", "alpha", "used", "mA")
	x.credit(at.Add(5*time.Minute), "s1", "", "alpha", "wrong", "mA")
	x.retiredKind(at.Add(6*time.Minute), "retire", "mA", "state")
	x.sourced(at.Add(7*time.Minute), "s1", fxTurn, "prompt", feedback.Item{ID: "mA", Rank: 1})
	// mB: hidden without kinds; its latest show says decision+pitfall.
	x.sourced(at, "s1", fxTurn, "search", feedback.Item{ID: "mB", Rank: 2, Kinds: "lesson"})
	x.sourced(at.Add(time.Minute), "s1", fxTurn, "search", feedback.Item{ID: "mB", Rank: 2, Kinds: "decision+pitfall"})
	x.credit(at.Add(2*time.Minute), "s1", "", "alpha", "confirmed", "mB")
	x.retiredKind(at.Add(8*time.Minute), "hide", "mB", "")
	// mC: forgotten, never shown, no kinds: unknown, never a kind.
	x.retiredKind(at.Add(9*time.Minute), "forget", "mC", "")
	// mD: a restore is no retirement; mE: retired before the window.
	x.retiredKind(at.Add(10*time.Minute), "unhide", "mD", "state")
	x.retiredKind(fxNow.Add(-9*24*time.Hour), "retire", "mE", "state")

	m := bankOf(x, x.query(7))["bank.churn"]
	if val(m) != 4 || m.Status != StatusOK {
		t.Fatalf("churn = %v (%s), want 4 (the restore counts there)", m.Value, m.Status)
	}
	got, ok := m.Extra["by_kind"].(map[string]retiredCell)
	if !ok {
		t.Fatalf("by_kind = %#v", m.Extra["by_kind"])
	}
	want := map[string]retiredCell{
		"state":    {Retired: 1, Shown: 3, Credited: 1},
		"decision": {Retired: 1, Shown: 2, Credited: 1},
		"pitfall":  {Retired: 1, Shown: 2, Credited: 1},
		"unknown":  {Retired: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("by kind %+v, want %+v", got, want)
	}
}
