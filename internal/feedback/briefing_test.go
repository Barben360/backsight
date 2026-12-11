package feedback

import (
	"reflect"
	"slices"
	"testing"
)

const testPage = BriefingPagePrefix + "billing-1a2b3c4d"

func evTurnN(sess, turn string, n, m int, machine bool) Event {
	return Event{Kind: "turn", Session: sess, Turn: turn, N: n, Machine: machine, TS: at(m)}
}

func evBriefing(sess, source, arm, inForce string, rules, m int) Event {
	return Event{Kind: KindBriefing, Session: sess, Project: "billing", Source: source, Arm: arm, InForce: inForce, Rules: rules, TS: at(m)}
}

// pageSession is a session briefed with a page and two listed memories,
// that credits the page in its fifth turn, at minute 200, long after its
// first turn ended.
func pageSession(sess string) []Event {
	return []Event{
		evBriefing(sess, "model", "model", "cut", 2, 0),
		evShows(sess, "", "", "briefing", 0, Item{ID: "o1", Rank: 1}, Item{ID: "o2", Rank: 2}),
		evShows(sess, "", "", "briefing", 0, Item{ID: testPage, Rank: 1}),
		evTurnN(sess, "p1", 1, 1, false),
		evShows(sess, "p1", "", "search", 2, Item{ID: "m9", Rank: 1}),
		evCredit(sess, "p1", "", "none", 3),
		evTurnN(sess, "p2", 2, 10, false),
		evTurnN(sess, "p3", 3, 60, false),
		evTurnN(sess, "p4", 4, 110, true), // a machine message: not a typed turn
		evCredit(sess, "p4", "", "used", 111, "o2", "m7"),
		evTurnN(sess, "p5", 5, 199, false),
		evCredit(sess, "p5", "", "used", 200, testPage),
	}
}

// Decision 0100 §1: a page's show settles at the end of its session, so a
// credit of the page in turn 5 counts as its credit. Settled with its
// first turn (the earlier rule), the tick at minute 120 decided it unknown
// and the credit came late.
func TestAPageCreditedInTurnFiveCountsAsACredit(t *testing.T) {
	events := pageSession("s1")
	early := events[:len(events)-2] // what the journal held at minute 120
	settled, _ := Decide(early, testParams, at(120))
	if slices.ContainsFunc(settled, func(s Settled) bool { return s.ID == testPage }) {
		t.Fatalf("the page settled while its session went on: %+v", settled)
	}
	events = append(events, Event{Kind: "settle", TS: at(120), Settled: settled})
	if got, _ := Decide(events, testParams, at(200+119)); slices.ContainsFunc(got, func(s Settled) bool { return s.ID == testPage }) {
		t.Fatalf("the page settled before its session was 2 h quiet: %+v", got)
	}
	got, late := Decide(events, testParams, at(200+120))
	o := outcomes(got)
	if o[key("s1", "", 0, testPage)] != OutcomeCredit || late != 0 {
		t.Errorf("page %q late %d, want credit and 0: %+v", o[key("s1", "", 0, testPage)], late, got)
	}
	// The memories the briefing listed keep settling with their turn.
	if slices.ContainsFunc(got, func(s Settled) bool { return s.ID == "o1" || s.ID == "o2" }) {
		t.Errorf("a listed memory waited for the session's end: %+v", got)
	}
}

// An uncredited page is shown when the main agent declared anything after
// it, any turn, else unknown; never a confident miss.
func TestAnUncreditedPageSettlesShownOrUnknownAtTheEnd(t *testing.T) {
	show := evShows("s1", "", "", "briefing", 0, Item{ID: testPage, Rank: 1})
	declared := []Event{show, evTurnN("s1", "p1", 1, 1, false), evTurnN("s1", "p2", 2, 10, false), evCredit("s1", "p2", "", "none", 11)}
	if got, _ := Decide(declared, testParams, at(11+120)); len(got) != 1 || got[0].Outcome != OutcomeShown {
		t.Errorf("declared in turn 2: %+v", got)
	}
	silent := []Event{show, evTurnN("s1", "p1", 1, 1, false), evTurnN("s1", "p2", 2, 10, false),
		evCredit("s1", "p2", "sub-1", "none", 11)} // a subagent's declaration is not the main agent's
	if got, _ := Decide(silent, testParams, at(11+120)); len(got) != 1 || got[0].Outcome != OutcomeUnknown {
		t.Errorf("never declared by the main agent: %+v", got)
	}
}

// Decision 0100 §3: the outcome counts the page credited in turn 5, the
// listed memories used in any turn, typed turns, memories used and the
// first turn's search; it waits for the session's end.
func TestBriefingOutcomeCountsTheWholeSession(t *testing.T) {
	events := pageSession("s1")
	if got := BriefingOutcomes(events, at(200+119)); len(got) != 0 {
		t.Fatalf("reported before the session was over: %+v", got)
	}
	got := BriefingOutcomes(events, at(200+120))
	if len(got) != 1 {
		t.Fatalf("outcomes %+v", got)
	}
	o := got[0]
	want := BriefingOutcome{Session: "s1", Project: "billing", Source: "model", Arm: "model", InForce: "cut", Rules: 2,
		Page: true, PageCredited: true, PageTurn: 5, Items: 2, UsedIDs: []string{"o2"}, Turns: 4, Used: 2, FirstSearched: true}
	o.Client = ""
	if !reflect.DeepEqual(o, want) {
		t.Errorf("outcome\n got %+v\nwant %+v", o, want)
	}
}

// A credit before the memory was shown (Used still counts it: the session
// used it), a wrong verdict and a subagent's first-turn search do not
// count for the briefing; a session without a briefing line or
// already reported is not reported.
func TestBriefingOutcomeRefusals(t *testing.T) {
	events := []Event{
		evCredit("s1", "", "", "used", 0, "o1"), // before the show
		evBriefing("s1", "recent", "recent", "", 0, 1),
		evShows("s1", "", "", "briefing", 1, Item{ID: "o1", Rank: 1}),
		evTurnN("s1", "p1", 1, 2, false),
		evShows("s1", "p1", "sub-1", "search", 3, Item{ID: "m9", Rank: 1}),
		evCredit("s1", "p1", "", "wrong", 4, "o1"),
		// s2: shows and credits, but no briefing line (a session started
		// before the line existed)
		evShows("s2", "", "", "briefing", 1, Item{ID: "o1", Rank: 1}),
		evCredit("s2", "p1", "", "used", 4, "o1"),
		// s3: reported by an earlier settle
		evBriefing("s3", "empty", "", "", 0, 1),
		{Kind: "settle", TS: at(200), Briefed: []string{"s3"}},
	}
	got := BriefingOutcomes(events, at(300))
	if len(got) != 1 || got[0].Session != "s1" {
		t.Fatalf("outcomes %+v", got)
	}
	if o := got[0]; o.Page || o.PageCredited || o.Items != 1 || len(o.UsedIDs) != 0 || o.Used != 1 || o.FirstSearched || o.Turns != 1 || o.Arm != "recent" {
		t.Errorf("outcome %+v", o)
	}
	// Events after now are not seen: the session is not over at minute 3.
	if got := BriefingOutcomes(events, at(3)); len(got) != 0 {
		t.Errorf("reported at minute 3: %+v", got)
	}
}

// The latest line of a session, whatever its kind or agent, keeps it open.
func TestASubagentKeepsTheSessionOpen(t *testing.T) {
	events := []Event{
		evBriefing("s1", "observations", "", "", 0, 0),
		evTurnN("s1", "p1", 1, 1, false),
		evStop("s1", "p1", "sub-1", "declared", 100),
	}
	if got := BriefingOutcomes(events, at(100+119)); len(got) != 0 {
		t.Errorf("reported while a subagent wrote 119 minutes ago: %+v", got)
	}
	if got := BriefingOutcomes(events, at(100+120)); len(got) != 1 {
		t.Errorf("not reported 2 h after the session's last line: %+v", got)
	}
}

// A listed memory counts as used only when a credit belongs to its
// briefing show: a credit belongs to the latest show of its memory before
// it. One shown again by a search or under a prompt is credited there,
// however many times.
func TestAListedMemoryIsUsedOnlyByACreditOfItsBriefingShow(t *testing.T) {
	brief := []Event{
		evBriefing("s1", "observations", "recent", "", 0, 0),
		evShows("s1", "", "", "briefing", 0, Item{ID: "o1", Rank: 1}),
		evTurnN("s1", "p1", 1, 1, false),
	}
	again := func(path string) Event { return evShows("s1", "p1", "", path, 2, Item{ID: "o1", Rank: 1}) }
	credit := func(verdict string, m int) Event { return evCredit("s1", "p1", "", verdict, m, "o1") }
	for name, c := range map[string]struct {
		more []Event
		used bool
	}{
		"used":                        {[]Event{credit("used", 3)}, true},
		"confirmed":                   {[]Event{credit("confirmed", 3)}, true},
		"wrong":                       {[]Event{credit("wrong", 3)}, false},
		"searched, then used":         {[]Event{again("search"), credit("used", 3)}, false},
		"recalled, then used":         {[]Event{again("prompt"), credit("used", 3)}, false},
		"opened, then used":           {[]Event{again("read"), credit("used", 3)}, true}, // the briefing led to it
		"searched, opened, then used": {[]Event{again("search"), evShows("s1", "p1", "", "read", 3, Item{ID: "o1", Rank: 1}), credit("used", 4)}, false},
		"used, then searched":         {[]Event{credit("used", 1), again("search")}, true},
		"searched, then used twice":   {[]Event{again("search"), credit("used", 3), credit("used", 4)}, false}, // the search took the credit: none reaches back
		"used, searched, used again":  {[]Event{credit("used", 1), again("search"), credit("used", 3)}, true},
		"listed as a fact's source":   {[]Event{again(PathSources), credit("used", 3)}, true}, // a sources show takes no credit
		"its show settled, then used": {[]Event{{Kind: "settle", TS: at(40), Settled: []Settled{{Key: key("s1", "", 0, "o1"), ID: "o1", At: at(0), Outcome: OutcomeShown}}}, credit("used", 50)}, true},
	} {
		got := BriefingOutcomes(append(slices.Clone(brief), c.more...), at(300))
		if len(got) != 1 {
			t.Fatalf("%s: outcomes %+v", name, got)
		}
		if used := slices.Equal(got[0].UsedIDs, []string{"o1"}); used != c.used || !used && len(got[0].UsedIDs) != 0 {
			t.Errorf("%s: used %v, want %v", name, got[0].UsedIDs, c.used)
		}
		if wantAny := name != "wrong"; (got[0].Used == 1) != wantAny {
			t.Errorf("%s: the session used %d memories", name, got[0].Used)
		}
	}
}

// A page given again at a compaction: a credit of its first show counts,
// made before the second, as does a confirmed one, and the turn is the
// first credit's.
func TestAPageGivenAgainKeepsItsFirstCredit(t *testing.T) {
	page := Item{ID: testPage, Rank: 1}
	for _, verdict := range []string{"used", "confirmed"} {
		events := []Event{
			evBriefing("s1", "model", "model", "kept", 1, 0),
			evShows("s1", "", "", "briefing", 0, page, Item{ID: "o1", Rank: 1}),
			evTurnN("s1", "p1", 1, 1, false),
			evTurnN("s1", "p2", 2, 10, false),
			evCredit("s1", "p2", "", verdict, 11, testPage, "o1"),
			evShows("s1", "p2", "", "briefing", 50, page, Item{ID: "o1", Rank: 1}),
			evTurnN("s1", "p3", 3, 60, false),
		}
		got := BriefingOutcomes(events, at(300))
		if len(got) != 1 || !got[0].PageCredited || got[0].PageTurn != 2 || got[0].Items != 1 || !slices.Equal(got[0].UsedIDs, []string{"o1"}) {
			t.Errorf("%s before the compaction: %+v", verdict, got)
		}
		events = append(events, evCredit("s1", "p3", "", "used", 61, testPage, "o1"))
		if got := BriefingOutcomes(events, at(300)); len(got) != 1 || got[0].PageTurn != 2 || len(got[0].UsedIDs) != 1 {
			t.Errorf("%s again after it: %+v", verdict, got)
		}
	}
}

// Listed at the start, nothing used in turn 1, found by a search and
// credited in turn 4, credited again in turn 5 without a new show: both
// credits are the search's, none the briefing's.
func TestASecondCreditNeverReachesBackToTheBriefing(t *testing.T) {
	events := []Event{
		evBriefing("s1", "observations", "recent", "", 0, 0),
		evShows("s1", "", "", "briefing", 0, Item{ID: "o1", Rank: 1}),
		evTurnN("s1", "p1", 1, 1, false),
		evCredit("s1", "p1", "", "none", 2),
		evTurnN("s1", "p4", 4, 60, false),
		evShows("s1", "p4", "", "search", 61, Item{ID: "o1", Rank: 1}),
		evCredit("s1", "p4", "", "used", 62, "o1"),
		evTurnN("s1", "p5", 5, 70, false),
		evCredit("s1", "p5", "", "used", 71, "o1"),
	}
	if got := BriefingOutcomes(events, at(300)); len(got) != 1 || len(got[0].UsedIDs) != 0 || got[0].Used != 1 {
		t.Errorf("outcome %+v, want o1 used by the session, not from its briefing", got)
	}
}
