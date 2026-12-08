package temporalset

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// two cases: one pair, one chain of three values.
var testCases = []Case{
	{ID: "runners", Query: "where do the CI jobs run now?", Kind: "state",
		Superseded: []Memory{{Text: "CI runs on self-hosted runners.", At: day(1)}},
		Current:    Memory{Text: "CI runs on GitHub-hosted runners.", At: day(9)}},
	{ID: "release", Query: "what is the latest release?", Kind: "state",
		Superseded: []Memory{{Text: "The latest release is v1.3.0.", At: day(1)}, {Text: "The latest release is v1.9.0.", At: day(5)}},
		Current:    Memory{Text: "The latest release is v1.10.0.", At: day(9)}},
}

func day(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }

func hits(pairs ...any) []Ranked {
	var out []Ranked
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, Ranked{Text: pairs[i].(string), Score: pairs[i+1].(float64)})
	}
	return out
}

func caseOf(r Report, id string) CaseResult {
	for _, c := range r.Cases {
		if c.ID == id {
			return c
		}
	}
	return CaseResult{}
}

func TestCurrentFirstAndStaleInTop3(t *testing.T) {
	r := Evaluate(testCases, map[string][]Ranked{
		// current first, the stale value second: current-first, stale in top 3
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.8),
		// the newer value ranked second, behind a superseded one
		"release": hits("The latest release is v1.9.0.", 0.95, "The latest release is v1.10.0.", 0.94, "noise", 0.5),
	})
	if c := caseOf(r, "runners"); !c.CurrentFirst || !c.StaleInTop3 || c.CurrentRank != 1 {
		t.Errorf("runners: %+v", c)
	}
	if c := caseOf(r, "release"); c.CurrentFirst || !c.StaleInTop3 || c.CurrentRank != 2 || c.BestSupersededRank != 1 {
		t.Errorf("release (newer ranked second): %+v", c)
	}
	if r.N != 2 || r.CurrentFirstAt1 != 0.5 || r.StaleInTop3 != 1 {
		t.Errorf("report %+v", r)
	}
}

func TestEdgeCases(t *testing.T) {
	r := Evaluate(testCases, map[string][]Ranked{
		// only the current value found: current-first, nothing stale
		"runners": hits("noise", 0.99, "CI runs on GitHub-hosted runners.", 0.5),
		// the current value absent: never current-first; the stale value at
		// rank 4 is outside the top 3
		"release": hits("a", 0.9, "b", 0.8, "c", 0.7, "The latest release is v1.3.0.", 0.6),
	})
	if c := caseOf(r, "runners"); !c.CurrentFirst || c.StaleInTop3 || c.CurrentRank != 2 || c.BestSupersededRank != 0 {
		t.Errorf("runners: %+v", c)
	}
	if c := caseOf(r, "release"); c.CurrentFirst || c.StaleInTop3 || c.CurrentRank != 0 || c.BestSupersededRank != 4 {
		t.Errorf("release: %+v", c)
	}
	// a case the ranking gave no answer for counts, as a miss
	r = Evaluate(testCases, map[string][]Ranked{"runners": hits("CI runs on GitHub-hosted runners.", 0.9)})
	if r.N != 2 || r.CurrentFirstAt1 != 0.5 || caseOf(r, "release").CurrentFirst {
		t.Errorf("a case without an answer: %+v", r)
	}
}

// A tie in score between the current value and a superseded one is
// reported, and judged by the order shown, either way.
func TestTieIsReportedAndJudgedByOrder(t *testing.T) {
	r := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on self-hosted runners.", 0.9, "CI runs on GitHub-hosted runners.", 0.9),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95),
	})
	if c := caseOf(r, "runners"); !c.Tie || c.CurrentFirst {
		t.Errorf("tie, superseded first: %+v", c)
	}
	if c := caseOf(r, "release"); !c.Tie || !c.CurrentFirst {
		t.Errorf("tie, current first: %+v", c)
	}
	if r.Ties != 2 || r.CurrentFirstAt1 != 0.5 {
		t.Errorf("report %+v", r)
	}
}

func TestCheckFailsWhenASupersededValueRanksFirst(t *testing.T) {
	good := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.8),
		"release": hits("The latest release is v1.10.0.", 0.95, "x", 0.5, "y", 0.4, "The latest release is v1.9.0.", 0.3),
	})
	base := good.Baseline("test")
	if fails := Check(good, base); len(fails) != 0 {
		t.Fatalf("the baseline's own report fails: %v", fails)
	}
	// the newer value of "release" now ranked second: a case current-first
	// by a clear margin in the baseline turned stale-first, stale-in-top-3
	// rose
	bad := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.8),
		"release": hits("The latest release is v1.9.0.", 0.95, "The latest release is v1.10.0.", 0.94),
	})
	fails := Check(bad, base)
	joined := strings.Join(fails, "\n")
	for _, want := range []string{"release: current-first", "stale-in-top-3 1.00 above"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failures %q lack %q", fails, want)
		}
	}
}

// A baseline recorded when today's ranking does badly passes today's
// report, and a better report too: later issues tighten it.
// A case is current-first by a decided margin only when the current
// value outscores every superseded one shown by more than DecidedMargin,
// or no superseded value is shown at all.
func TestDecidedOnlyByAMargin(t *testing.T) {
	r := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.9-DecidedMargin/2),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95-2*DecidedMargin),
	})
	if c := caseOf(r, "runners"); !c.CurrentFirst || c.Decided {
		t.Errorf("current-first by less than the margin: %+v", c)
	}
	if c := caseOf(r, "release"); !c.CurrentFirst || !c.Decided {
		t.Errorf("current-first by twice the margin: %+v", c)
	}
	r = Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95),
	})
	if c := caseOf(r, "runners"); !c.Decided {
		t.Errorf("no superseded value shown: %+v", c)
	}
	if c := caseOf(r, "release"); !c.CurrentFirst || c.Decided {
		t.Errorf("a tie won by order: %+v", c)
	}
	if b := r.Baseline("test"); !slices.Equal(b.DecidedCurrentFirst, []string{"runners"}) || b.CurrentFirstAt1 != 1 {
		t.Errorf("baseline %+v, want only the decided case gated", b)
	}
}

// Only the cases the baseline won by a decided margin are gated one by
// one: one won by a tie's order (memory ids) flipping fails only through
// current-first@1; a decided one flipping is named.
func TestCheckGatesOnlyDecidedCases(t *testing.T) {
	base := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.5),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95),
	}).Baseline("test")
	tieFlipped := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.5),
		"release": hits("The latest release is v1.9.0.", 0.95, "The latest release is v1.10.0.", 0.95),
	})
	if fails := Check(tieFlipped, base); len(fails) != 1 || !strings.HasPrefix(fails[0], "current-first@1") {
		t.Errorf("a tie-won case flipping: failures %q, want current-first@1 alone", fails)
	}
	decidedFlipped := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on self-hosted runners.", 0.9, "CI runs on GitHub-hosted runners.", 0.5),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95),
	})
	if fails := Check(decidedFlipped, base); len(fails) != 2 || !strings.HasPrefix(fails[0], "runners: current-first") {
		t.Errorf("a decided case flipping: failures %q", fails)
	}
}

func TestCheckPassesAtOrAboveTheBaseline(t *testing.T) {
	poor := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on self-hosted runners.", 0.9, "CI runs on GitHub-hosted runners.", 0.8),
		"release": hits("The latest release is v1.9.0.", 0.95, "The latest release is v1.10.0.", 0.94),
	})
	base := poor.Baseline("test")
	if base.CurrentFirstAt1 != 0 || base.StaleInTop3 != 1 || len(base.DecidedCurrentFirst) != 0 {
		t.Fatalf("baseline %+v", base)
	}
	if fails := Check(poor, base); len(fails) != 0 {
		t.Errorf("today's report against its own baseline: %v", fails)
	}
	better := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.94),
	})
	if fails := Check(better, base); len(fails) != 0 {
		t.Errorf("a better report: %v", fails)
	}
}

func TestFixtureIsWellFormed(t *testing.T) {
	cases := Cases()
	if len(cases) < 12 {
		t.Errorf("%d cases, want at least 12", len(cases))
	}
	texts := map[string]bool{}
	ids := map[string]bool{}
	for _, c := range cases {
		if ids[c.ID] || c.ID == "" || strings.TrimSpace(c.Query) == "" || c.Kind == "" || len(c.Superseded) == 0 {
			t.Errorf("case %+v", c)
		}
		ids[c.ID] = true
		for _, m := range append(slices.Clone(c.Superseded), c.Current) {
			if texts[m.Text] || strings.TrimSpace(m.Text) == "" {
				t.Errorf("%s: text %q empty or repeated", c.ID, m.Text)
			}
			texts[m.Text] = true
			if !m.At.Before(c.Current.At) && m.Text != c.Current.Text {
				t.Errorf("%s: superseded %q not older than the current value", c.ID, m.Text)
			}
		}
	}
	for _, d := range Distractors() {
		if texts[d.Text] {
			t.Errorf("distractor %q repeats a case's text", d.Text)
		}
		texts[d.Text] = true
	}
	b, err := LoadBaseline()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range b.DecidedCurrentFirst {
		if !ids[id] {
			t.Errorf("baseline names unknown case %q", id)
		}
	}
	if b.CurrentFirstAt1 < 0 || b.CurrentFirstAt1 > 1 || b.StaleInTop3 < 0 || b.StaleInTop3 > 1 || b.Cases != len(cases) {
		t.Errorf("baseline %+v for %d cases", b, len(cases))
	}
}

// grouped is a hit the date tie-break ranked with its group's first
// reranker score, lead (0: its own).
func grouped(text string, score, lead float64) Ranked {
	return Ranked{Text: text, Score: score, Reranker: score, Group: lead}
}

// A current value the date ranked first within its group is decided when
// both values sit far enough inside the margin that a drift of
// DecidedMargin keeps them grouped; narrowly inside, it is reported as
// won by date, not gated; without the tie-break nothing is won by date.
func TestDateWinIsDecidedWellInsideTheMargin(t *testing.T) {
	const margin = 0.01
	rankings := map[string][]Ranked{
		// the superseded value leads the group, the current one 0.003 under it
		"runners": {grouped("CI runs on GitHub-hosted runners.", 0.987, 0.99), grouped("CI runs on self-hosted runners.", 0.99, 0)},
		// 0.008 under the lead: grouped, but a drift of 0.005 splits them
		"release": {grouped("The latest release is v1.10.0.", 0.982, 0.99), grouped("The latest release is v1.9.0.", 0.99, 0)},
	}
	r := EvaluateTiebreak(testCases, rankings, margin)
	if c := caseOf(r, "runners"); !c.CurrentFirst || !c.ByDate || !c.Decided {
		t.Errorf("well inside the margin: %+v", c)
	}
	if c := caseOf(r, "release"); !c.CurrentFirst || !c.ByDate || c.Decided {
		t.Errorf("narrowly inside the margin: %+v", c)
	}
	if !strings.Contains(r.Table(), "current-first (date)") {
		t.Errorf("the table does not say the date decided:\n%s", r.Table())
	}
	r = Evaluate(testCases, rankings)
	if c := caseOf(r, "runners"); c.ByDate || c.Decided {
		t.Errorf("without the tie-break: %+v", c)
	}
	// two hits that were not grouped (each its own lead) are no date win
	r = EvaluateTiebreak(testCases, map[string][]Ranked{
		"runners": {grouped("CI runs on GitHub-hosted runners.", 0.9, 0), grouped("CI runs on self-hosted runners.", 0.9, 0)},
	}, margin)
	if c := caseOf(r, "runners"); c.ByDate || c.Decided {
		t.Errorf("not grouped: %+v", c)
	}
}

// Once a baseline is recorded, a lower current-first@1 fails the gate.
func TestCheckFailsBelowTheBaselinesCurrentFirst(t *testing.T) {
	base := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.9),
		"release": hits("The latest release is v1.10.0.", 0.95, "The latest release is v1.9.0.", 0.95),
	}).Baseline("test")
	worse := Evaluate(testCases, map[string][]Ranked{
		"runners": hits("CI runs on GitHub-hosted runners.", 0.9, "CI runs on self-hosted runners.", 0.9),
		"release": hits("The latest release is v1.9.0.", 0.95, "The latest release is v1.10.0.", 0.95),
	})
	if fails := Check(worse, base); len(fails) != 1 || !strings.Contains(fails[0], "current-first@1 0.50 below the baseline's 1.00") {
		t.Errorf("failures %q", fails)
	}
}
