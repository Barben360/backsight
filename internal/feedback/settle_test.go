package feedback

import (
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/state"
)

var (
	t0         = time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	testParams = Params{ConfidentRank: 2, MissHalfLife: 90 * 24 * time.Hour, CreditHalfLife: 365 * 24 * time.Hour, TurnTimeout: TurnTimeout}
)

// at is t0 plus m minutes.
func at(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

// fixedClock is a clock that always reads t.
func fixedClock(t time.Time) func() time.Time { return func() time.Time { return t } }

func evTurn(sess, turn string, m int) Event {
	return Event{Kind: "turn", Session: sess, Turn: turn, TS: at(m)}
}

func evShows(sess, turn, agent, path string, m int, items ...Item) Event {
	return Event{Kind: "shows", Session: sess, Turn: turn, Agent: agent, Path: path, TS: at(m), Items: items}
}

func evCredit(sess, turn, agent, verdict string, m int, ids ...string) Event {
	return Event{Kind: "credit", Session: sess, Turn: turn, Agent: agent, Verdict: verdict, TS: at(m), IDs: ids}
}

func evStop(sess, turn, agent, outcome string, m int) Event {
	return Event{Kind: "stop", Session: sess, Turn: turn, Agent: agent, Outcome: outcome, TS: at(m)}
}

// key is the settle key of id shown in sess's turn at minute m.
func key(sess, turn string, m int, id string) string {
	return sess + "|" + turn + "|" + strconv.FormatInt(at(m).UnixNano(), 10) + "|" + id
}

func outcomes(settled []Settled) map[string]string {
	out := map[string]string{}
	for _, s := range settled {
		out[s.Key] = s.Outcome
	}
	return out
}

// A credit goes to the latest show of its id not yet credited. The
// earlier show, top-ranked in a turn that declared none, is shown, not a
// confident miss: its session used the memory later (issue 399).
func TestCreditAttachesToTheLatestUncreditedShow(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "search", 1, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "", "none", 2),
		evTurn("s1", "p2", 10),
		evTurn("s1", "p3", 20),
		evShows("s1", "p3", "", "search", 21, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p3", "", "used", 22, "m1"),
		evTurn("s1", "p4", 30),
	}
	got, late := Decide(events, testParams, at(120))
	want := map[string]string{key("s1", "p1", 1, "m1"): "shown", key("s1", "p3", 21, "m1"): "credit"}
	if o := outcomes(got); len(got) != 2 || o[key("s1", "p1", 1, "m1")] != want[key("s1", "p1", 1, "m1")] || o[key("s1", "p3", 21, "m1")] != "credit" || late != 0 {
		t.Errorf("got %+v late %d, want %v", got, late, want)
	}
}

// Each show earns at most one credit: a second credit with no uncredited
// show left is late and counts nowhere.
func TestCreditsNeverExceedShows(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "", "used", 2, "m1"),
		evTurn("s1", "p2", 10),
		evCredit("s1", "p2", "", "used", 11, "m1"),
		evCredit("s2", "q1", "", "used", 12, "m1"), // another session's credit never reaches s1's shows
		evTurn("s1", "p3", 20),
	}
	got, late := Decide(events, testParams, at(120))
	if len(got) != 1 || got[0].Outcome != "credit" || got[0].ID != "m1" || !got[0].At.Equal(at(1)) || late != 2 {
		t.Errorf("got %+v late %d, want one credit and 2 late", got, late)
	}
}

func TestMissesNeedADeclaredTurnAndATopRank(t *testing.T) {
	events := []Event{
		// Declared first turn: only a top-ranked prompt, search or gate
		// show misses; the briefing before it belongs to it.
		evShows("s1", "", "", "briefing", -1, Item{ID: "brief", Rank: 1}),
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "top", Rank: 1}, Item{ID: "low", Rank: 3}),
		evShows("s1", "p1", "", "read", 2, Item{ID: "read"}),
		evShows("s1", "p1", "", "failure", 2, Item{ID: "fail", Rank: 1}),
		evShows("s1", "p1", "", "gate", 3, Item{ID: "gate", Rank: 2}),
		evShows("s1", "p1", "", "search", 3, Item{ID: "search", Rank: 1}),
		evCredit("s1", "p1", "", "none", 4),
		evStop("s1", "p1", "", "declared", 5),
		// Undeclared, blocked then undeclared, interrupted: unknown.
		evTurn("s1", "p2", 10),
		evShows("s1", "p2", "", "prompt", 11, Item{ID: "undeclared", Rank: 1}),
		evStop("s1", "p2", "", "undeclared", 12),
		evTurn("s1", "p3", 20),
		evShows("s1", "p3", "", "search", 21, Item{ID: "blocked", Rank: 1}),
		evStop("s1", "p3", "", "blocked", 22),
		evStop("s1", "p3", "", "undeclared", 23),
		evTurn("s1", "p4", 30),
		evShows("s1", "p4", "", "gate", 31, Item{ID: "interrupted", Rank: 1}),
		evTurn("s1", "p5", 40),
		// A subagent's declaration does not declare the main agent's turn.
		evShows("s1", "p5", "", "prompt", 41, Item{ID: "main", Rank: 1}),
		evShows("s1", "p5", "sub1", "search", 41, Item{ID: "sub", Rank: 1}),
		evCredit("s1", "p5", "sub1", "none", 42),
		evTurn("s1", "p6", 50),
		// A credit after its show settled: no credit, and it is late.
		evTurn("s2", "q1", 0),
		evShows("s2", "q1", "", "prompt", 1, Item{ID: "settled", Rank: 1}),
		evCredit("s2", "q1", "", "none", 2),
		evTurn("s2", "q2", 10),
		{Kind: "settle", TS: at(60), Settled: []Settled{{Key: key("s2", "q1", 1, "settled"), ID: "settled", At: at(1), Outcome: "confident_miss"}}},
		evCredit("s2", "q2", "", "used", 70, "settled"),
	}
	got, late := Decide(events, testParams, at(200))
	want := map[string]string{
		key("s1", "", -1, "brief"):         "shown",
		key("s1", "p1", 1, "top"):          "confident_miss",
		key("s1", "p1", 1, "low"):          "shown",
		key("s1", "p1", 2, "read"):         "shown",
		key("s1", "p1", 2, "fail"):         "shown",
		key("s1", "p1", 3, "gate"):         "confident_miss",
		key("s1", "p1", 3, "search"):       "confident_miss",
		key("s1", "p2", 11, "undeclared"):  "unknown",
		key("s1", "p3", 21, "blocked"):     "unknown",
		key("s1", "p4", 31, "interrupted"): "unknown",
		key("s1", "p5", 41, "main"):        "unknown",
		key("s1", "p5", 41, "sub"):         "confident_miss",
	}
	o := outcomes(got)
	if len(got) != len(want) || late != 1 {
		t.Errorf("got %d decisions, late %d; want %d and 1: %+v", len(got), late, len(want), got)
	}
	for k, w := range want {
		if o[k] != w {
			t.Errorf("%s: got %q, want %q", k, o[k], w)
		}
	}
}

func TestOpenTurnWaits(t *testing.T) {
	events := []Event{
		evTurn("over", "p1", 0),
		evShows("over", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evTurn("over", "p2", 5),
		evTurn("open", "q1", 0),
		evShows("open", "q1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evTurn("stopped", "r1", 0),
		evShows("stopped", "r1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evStop("stopped", "r1", "", "undeclared", 2),
		// A subagent's stop does not end the main agent's turn.
		evTurn("sub", "u1", 0),
		evShows("sub", "u1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evStop("sub", "u1", "a7", "declared", 2),
	}
	sessions := func(m int) map[string]bool {
		got, _ := Decide(events, testParams, at(m))
		out := map[string]bool{}
		for _, s := range got {
			out[strings.SplitN(s.Key, "|", 2)[0]] = true
		}
		return out
	}
	if got := sessions(11); len(got) != 0 {
		t.Errorf("10 min old: decided %v", got)
	}
	if got := sessions(32); len(got) != 2 || !got["over"] || !got["stopped"] {
		t.Errorf("31 min old: decided %v, want over and stopped", got)
	}
	if got := sessions(121); len(got) != 4 {
		t.Errorf("2 h old: decided %v, want all four", got)
	}
}

// writeJournal appends events to dir's journal, each in the month file of
// its own ts.
func writeJournal(t *testing.T, dir string, events ...Event) {
	t.Helper()
	j := NewJournal(dir, Common{})
	for _, e := range events {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
}

// settleKeys counts how often each show key appears in the journal's
// settle events.
func settleKeys(t *testing.T, dir string) map[string]int {
	t.Helper()
	events, _, err := Read(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	n := map[string]int{}
	for _, e := range events {
		for _, s := range e.Settled {
			n[s.Key]++
		}
	}
	return n
}

func sampleSession() []Event {
	return []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}, Item{ID: "m2", Rank: 2}),
		evCredit("s1", "p1", "", "used", 2, "m1"),
		evTurn("s1", "p2", 10),
		evShows("s1", "p2", "", "search", 11, Item{ID: "m3", Rank: 4}),
		evStop("s1", "p2", "", "undeclared", 12),
	}
}

func TestSettleIsIdempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	now := at(120)
	first, err := LegacySettle(dir, testParams, fixedClock(now))
	if err != nil || first.Shows != 3 || first.Credits != 1 || first.Misses != 1 || first.Unknown != 1 {
		t.Fatalf("first settle: %+v %v", first, err)
	}
	l1, err := LoadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LegacySettle(dir, testParams, fixedClock(now.Add(15*time.Minute)))
	if err != nil || second != (SettleResult{}) {
		t.Errorf("second settle: %+v %v", second, err)
	}
	l2, _ := LoadLedger(dir)
	assertSameEntries(t, l1, l2, 0)
	for k, n := range settleKeys(t, dir) {
		if n != 1 {
			t.Errorf("%s settled %d times", k, n)
		}
	}
	if e := l2.Memories["m1"]; e.Shown != 1 || e.Credits != 1 || !e.LastCredited.Equal(at(1)) || e.Misses != 0 {
		t.Errorf("m1: %+v", e)
	}
	if e := l2.Memories["m2"]; e.Shown != 1 || e.Misses != 1 || e.Credits != 0 {
		t.Errorf("m2: %+v", e)
	}
	if !l2.Watermark.Equal(now.Add(15*time.Minute)) || l2.Schema != LedgerSchema {
		t.Errorf("watermark %v schema %d", l2.Watermark, l2.Schema)
	}

	// Two settles at once: one holds the lock, the other changes nothing.
	dir = filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var held *state.HeldError
			if _, err := LegacySettle(dir, testParams, fixedClock(now)); err != nil && !errors.As(err, &held) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := LegacySettle(dir, testParams, fixedClock(now)); err != nil {
		t.Fatal(err)
	}
	keys := settleKeys(t, dir)
	for k, n := range keys {
		if n != 1 {
			t.Errorf("concurrent: %s settled %d times", k, n)
		}
	}
	l3, _ := LoadLedger(dir)
	if len(keys) != 3 {
		t.Errorf("concurrent: %d keys settled, want 3", len(keys))
	}
	assertSameEntries(t, l1, l3, 0)
}

// A session resumed after its turns settled: its new shows settle, the old
// ones never again, and a credit goes to the new show of its id.
func TestResumedSessionSettlesOnlyNewShows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir,
		evShows("s1", "", "", "briefing", -1, Item{ID: "m1", Rank: 1}),
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "", "none", 2),
		evStop("s1", "p1", "", "declared", 3),
	)
	if res, err := LegacySettle(dir, testParams, fixedClock(at(180))); err != nil || res.Shows != 2 || res.Misses != 1 {
		t.Fatalf("first settle: %+v %v", res, err)
	}
	// Resumed a day later: a new briefing, belonging to the first turn
	// after it, and a credit for m1.
	writeJournal(t, dir,
		evShows("s1", "", "", "briefing", 1440, Item{ID: "m1", Rank: 1}),
		evTurn("s1", "p9", 1441),
		evShows("s1", "p9", "", "prompt", 1442, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p9", "", "used", 1443, "m1"),
		evStop("s1", "p9", "", "declared", 1444),
	)
	res, err := LegacySettle(dir, testParams, fixedClock(at(1440+180)))
	if err != nil || res.Shows != 2 || res.Credits != 1 || res.Misses != 0 || res.Unknown != 0 || res.Late != 0 {
		t.Fatalf("after resume: %+v %v", res, err)
	}
	keys := settleKeys(t, dir)
	if len(keys) != 4 {
		t.Errorf("%d keys settled, want 4: %v", len(keys), keys)
	}
	for k, n := range keys {
		if n != 1 {
			t.Errorf("%s settled %d times", k, n)
		}
	}
	l, _ := LoadLedger(dir)
	if e := l.Memories["m1"]; e.Shown != 4 || e.Credits != 1 || e.Misses != 1 || !e.LastCredited.Equal(at(1442)) {
		t.Errorf("m1: %+v", e)
	}
}

func TestLoadLedgerRefusesAnUnknownSchema(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	_ = os.MkdirAll(dir, 0o700)
	if l, err := LoadLedger(dir); err != nil || len(l.Memories) != 0 {
		t.Errorf("missing ledger: %+v %v", l, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), []byte(`{"schema":99,"memories":{"m1":{"shown":3}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := LoadLedger(dir); err == nil || len(l.Memories) != 0 {
		t.Errorf("unknown schema: %+v %v", l, err)
	}
	// Settle leaves a newer binary's ledger alone and journals nothing.
	writeJournal(t, dir, sampleSession()...)
	if _, err := LegacySettle(dir, testParams, fixedClock(at(120))); err == nil {
		t.Error("settle over an unknown ledger schema succeeded")
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "ledger.json")); string(raw) != `{"schema":99,"memories":{"m1":{"shown":3}}}` {
		t.Errorf("ledger rewritten: %s", raw)
	}
	if len(settleKeys(t, dir)) != 0 {
		t.Error("a settle was journaled")
	}
}

// A memory forgotten after it was shown and before its show settled: the
// show is settled as forgotten, counted nowhere, never decided again, and
// a rebuild agrees. A show after the forget counts.
func TestForgetBeforeSettleKeepsTheEntryGone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir,
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}, Item{ID: "m2", Rank: 2}),
		evCredit("s1", "p1", "", "used", 2, "m1"),
		Event{Kind: "forget", TS: at(5), IDs: []string{"m1"}},
		evStop("s1", "p1", "", "declared", 6),
	)
	res, err := LegacySettle(dir, testParams, fixedClock(at(120)))
	if err != nil || res.Shows != 1 || res.Credits != 0 || res.Misses != 1 {
		t.Fatalf("settle: %+v %v", res, err)
	}
	live, _ := LoadLedger(dir)
	if _, ok := live.Memories["m1"]; ok || live.Memories["m2"].Shown != 1 {
		t.Errorf("live after a forget before settle: %+v", live.Memories)
	}
	if again, err := LegacySettle(dir, testParams, fixedClock(at(240))); err != nil || again != (SettleResult{}) {
		t.Errorf("second settle: %+v %v", again, err)
	}
	if k := settleKeys(t, dir); k[key("s1", "p1", 1, "m1")] != 1 {
		t.Errorf("the forgotten show is not marked settled once: %v", k)
	}
	rebuilt, _ := Rebuild(dir, testParams, false, true)
	assertSameEntries(t, live, rebuilt, 0)

	// Shown again after the forget: that show counts.
	writeJournal(t, dir,
		evTurn("s1", "p2", 300),
		evShows("s1", "p2", "", "search", 301, Item{ID: "m1", Rank: 3}),
		evStop("s1", "p2", "", "undeclared", 302),
	)
	if res, err := LegacySettle(dir, testParams, fixedClock(at(420))); err != nil || res.Shows != 1 {
		t.Fatalf("settle after the new show: %+v %v", res, err)
	}
	live, _ = LoadLedger(dir)
	if live.Memories["m1"].Shown != 1 {
		t.Errorf("m1 shown after its forget: %+v", live.Memories["m1"])
	}
	rebuilt, _ = Rebuild(dir, testParams, false, true)
	assertSameEntries(t, live, rebuilt, 0)
}

// The facts a Sources: answer listed are journaled as shows only so that
// the next verdict can name them: never settled, they add no show and no
// miss, and the live ledger still equals a rebuild.
func TestSourcesShowsAreNeverSettled(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir,
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "obs", Rank: 1}),
		evShows("s1", "p1", "", PathSources, 2, Item{ID: "src1"}, Item{ID: "src2"}),
		evCredit("s1", "p1", "", "outdated", 3, "src1"),
		evStop("s1", "p1", "", "declared", 4),
	)
	res, err := LegacySettle(dir, testParams, fixedClock(at(180)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Shows != 1 || res.Misses != 1 {
		t.Errorf("settled %+v, want the prompt show alone (a miss)", res)
	}
	live, err := LoadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"src1", "src2"} {
		if m, ok := live.Memories[id]; ok {
			t.Errorf("%s, only listed as a source, has an entry: %+v", id, m)
		}
	}
	if m := live.Memories["obs"]; m.Shown != 1 {
		t.Errorf("obs %+v", m)
	}
	rebuilt, err := Rebuild(dir, testParams, false, true)
	if err != nil {
		t.Fatal(err)
	}
	assertSameEntries(t, live, rebuilt, 0)
}

// Replayed with the parameters the journal was settled with, the journal
// gives the live ledger back: every show re-decided at the settle's time,
// the recorded settle events left out (a settle that says otherwise
// changes nothing), imports, forgets, retirements and hidings folded as
// Fold does. Another confident rank changes the misses; another credit
// half-life the credits.
func TestReplayWithCurrentParamsChangesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	events := randomJournal(rand.New(rand.NewPCG(3, 74)), 400, 30)
	end := t0
	for _, e := range events {
		end = laterOf(end, e.TS)
	}
	imported := ImportEvent("telemetry", "s-old", []ImportShow{{Session: "s-old", Ref: "1", Path: "prompt", ID: "m1", Rank: 1, At: at(-600), Credit: true}}, testParams)
	imported.TS = at(-1)
	events = append(events, imported)
	writeJournal(t, dir, events...)
	now := end.Add(3 * time.Hour)
	if _, err := LegacySettle(dir, testParams, fixedClock(now)); err != nil {
		t.Fatal(err)
	}
	live, err := LoadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := Read(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	misses, credits := 0.0, 0.0
	for _, m := range live.Memories {
		misses, credits = misses+m.Misses, credits+m.Credits
	}
	if misses == 0 || credits == 0 || live.Memories["m1"].Imported.Credits != 1 {
		t.Fatalf("a weak sample: misses %v, credits %v, m1 %+v", misses, credits, live.Memories["m1"])
	}
	replayed := Replay(all, testParams, now)
	assertSameEntries(t, live, replayed, 1e-9)
	if replayed.Memories["m1"].Imported != live.Memories["m1"].Imported {
		t.Errorf("imported %+v, live %+v", replayed.Memories["m1"].Imported, live.Memories["m1"].Imported)
	}

	// A recorded settle is not trusted: every show is decided again.
	var some Settled
	for _, s := range all[len(all)-1].Settled {
		if s.Outcome == OutcomeShown || s.Outcome == OutcomeUnknown {
			some = s
			break
		}
	}
	if some.Key == "" {
		t.Fatal("no show settled as shown")
	}
	some.Outcome = OutcomeCredit
	planted := append(slices.Clone(all), Event{Kind: "settle", TS: now.Add(-time.Hour), Settled: []Settled{some}})
	assertSameEntries(t, live, Replay(planted, testParams, now), 1e-9)

	other := testParams
	other.ConfidentRank = 1
	if fewer := Replay(all, other, now); sumOf(fewer, func(m Entry) float64 { return m.Misses }) >= misses {
		t.Errorf("confident rank 1: misses %v, not fewer than %v", sumOf(fewer, func(m Entry) float64 { return m.Misses }), misses)
	}
	other = testParams
	other.CreditHalfLife = 7 * 24 * time.Hour
	if faded := Replay(all, other, now); sumOf(faded, func(m Entry) float64 { return m.DecayedTo(now, other).Credits }) >= credits {
		t.Errorf("a 7-day credit half-life leaves credits %v of %v", sumOf(faded, func(m Entry) float64 { return m.DecayedTo(now, other).Credits }), credits)
	}
}

func sumOf(l Ledger, f func(Entry) float64) float64 {
	s := 0.0
	for _, m := range l.Memories {
		s += f(m)
	}
	return s
}

// settleLines is the settled shows of each settle line of dir's journal,
// in file order.
func settleLines(t *testing.T, dir string) [][]Settled {
	t.Helper()
	events, _, err := Read(dir, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var lines [][]Settled
	for _, e := range events {
		if e.Kind == "settle" {
			lines = append(lines, e.Settled)
		}
	}
	return lines
}

// Settle lines that repeat a key (a settle run while its lock was wrongly
// broken, a ledger write that failed): the live ledger counts each show
// once, as a rebuild does, whether the key was already counted or comes
// twice after the watermark.
func TestFoldCountsASettledKeyOnce(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	if _, err := LegacySettle(dir, testParams, fixedClock(at(120))); err != nil {
		t.Fatal(err)
	}
	counted := settleLines(t, dir)[0]
	fresh := Settled{Key: "s2|q1|1|m9", ID: "m9", At: at(100), Outcome: OutcomeCredit}
	writeJournal(t, dir,
		Event{Kind: "settle", TS: at(125), Settled: counted},
		Event{Kind: "settle", TS: at(126), Settled: []Settled{fresh}},
		Event{Kind: "settle", TS: at(127), Settled: []Settled{fresh}},
	)
	if _, err := LegacySettle(dir, testParams, fixedClock(at(130))); err != nil {
		t.Fatal(err)
	}
	live, err := LoadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m1, m9 := live.Memories["m1"], live.Memories["m9"]; m1.Shown != 1 || m1.Credits != 1 || m9.Shown != 1 || m9.Credits != 1 {
		t.Errorf("m1 %+v, m9 %+v: want each shown and credited once", m1, m9)
	}
	rebuilt, err := Rebuild(dir, testParams, false, true)
	if err != nil {
		t.Fatal(err)
	}
	assertSameEntries(t, live, rebuilt, 1e-9)
}

// A ledger.json that does not parse: the settle keeps it aside as
// ledger.json.corrupt-<unix s>, rebuilds the ledger from the journal as
// feedback rebuild does, then settles as usual and says so.
func TestSettleRebuildsACorruptLedger(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	if _, err := LegacySettle(dir, testParams, fixedClock(at(120))); err != nil {
		t.Fatal(err)
	}
	writeJournal(t, dir,
		Event{Kind: KindRetire, TS: at(125), IDs: []string{"m1"}, Verdict: "wrong"},
		evTurn("s1", "p3", 130),
		evShows("s1", "p3", "", "prompt", 131, Item{ID: "m4", Rank: 1}),
		evStop("s1", "p3", "", "undeclared", 132),
	)
	garbage := []byte(`{"schema":1,"memories":{"m1":`)
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), garbage, 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := Current(dir); err == nil || len(l.Memories) != 0 {
		t.Errorf("before the settle, recall reads %+v, %v: want an empty ledger and an error", l.Memories, err)
	}
	res, err := LegacySettle(dir, testParams, fixedClock(at(200)))
	if err != nil {
		t.Fatal(err)
	}
	corrupt := "ledger.json.corrupt-" + strconv.FormatInt(at(200).Unix(), 10)
	if res.Rebuilt != corrupt || res.Shows != 1 {
		t.Errorf("result %+v, want %s kept aside and one show settled", res, corrupt)
	}
	if kept, err := os.ReadFile(filepath.Join(dir, corrupt)); err != nil || string(kept) != string(garbage) {
		t.Errorf("%s: %q %v", corrupt, kept, err)
	}
	live, err := LoadLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m1, m4 := live.Memories["m1"], live.Memories["m4"]; m1.Shown != 1 || m1.Wrong != 1 || m4.Shown != 1 {
		t.Errorf("m1 %+v, m4 %+v", m1, m4)
	}
	rebuilt, err := Rebuild(dir, testParams, false, true)
	if err != nil {
		t.Fatal(err)
	}
	assertSameEntries(t, live, rebuilt, 1e-9)
	// A readable ledger is settled as usual: nothing kept aside again.
	if res, err := LegacySettle(dir, testParams, fixedClock(at(300))); err != nil || res.Rebuilt != "" {
		t.Errorf("next settle: %+v %v", res, err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "ledger.json.corrupt-*")); len(files) != 1 {
		t.Errorf("corrupt files %v", files)
	}
}

// Settle reads its clock once it holds the ledger lock: a settle that
// waited for it decides at the time it runs.
func TestSettleReadsTheClockUnderTheLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	reads := 0
	clock := func() time.Time {
		reads++
		var held *state.HeldError
		release, err := lockLedger(dir)
		switch {
		case err == nil:
			release()
			t.Error("the clock was read before the ledger lock was held")
		case !errors.As(err, &held):
			t.Error(err)
		}
		return at(120)
	}
	if res, err := LegacySettle(dir, testParams, clock); err != nil || res.Shows != 3 || reads != 1 {
		t.Errorf("%+v %v, clock read %d time(s)", res, err, reads)
	}
}

// A corrupt ledger met again within the same second: the copy kept
// before stays as it was, the new one takes a suffixed name.
func TestSettleKeepsEveryCorruptLedgerCopy(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	corrupt := "ledger.json.corrupt-" + strconv.FormatInt(at(200).Unix(), 10)
	if err := os.WriteFile(filepath.Join(dir, corrupt), []byte("earlier"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ledger.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := LegacySettle(dir, testParams, fixedClock(at(200)))
	if err != nil || res.Rebuilt != corrupt+"-2" {
		t.Fatalf("%+v %v, want the copy kept as %s-2", res, err, corrupt)
	}
	for name, want := range map[string]string{corrupt: "earlier", corrupt + "-2": "{not json"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
	if l, err := LoadLedger(dir); err != nil || l.Memories["m1"].Shown != 1 {
		t.Errorf("ledger %+v %v", l.Memories, err)
	}
}

// A hook wrote into the next month's file before the settle took the
// journal's end: recall still sees a retirement journaled after the
// settle into the month of its watermark.
func TestSettleOffsetAcrossAMonthChange(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "feedback")
	writeJournal(t, dir, sampleSession()...)
	writeJournal(t, dir, evTurn("s2", "q1", 40*24*60)) // the next month's file
	if _, err := LegacySettle(dir, testParams, fixedClock(at(120))); err != nil {
		t.Fatal(err)
	}
	j := NewJournal(dir, Common{Session: "s1"})
	j.now = func() time.Time { return at(119) } // stamped just after the watermark: this month
	if err := j.AppendFolded(Event{Kind: KindRetire, IDs: []string{"m1"}, Verdict: "wrong"}); err != nil {
		t.Fatal(err)
	}
	if l, err := Current(dir); err != nil || l.Memories["m1"].Wrong != 1 {
		t.Errorf("current m1 %+v %v, want the retirement", l.Memories["m1"], err)
	}
}

// A top-ranked show credited confirmed settles as a credit, not a
// confident miss: the session established the fact on its own.
func TestConfirmedCreditSettlesAsACredit(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "", "confirmed", 2, "m1"),
		evTurn("s1", "p2", 10),
	}
	got, late := Decide(events, testParams, at(120))
	if o := outcomes(got); len(got) != 1 || o[key("s1", "p1", 1, "m1")] != "credit" || late != 0 {
		t.Errorf("got %+v late %d, want one credit", got, late)
	}
}

// Confirmed and used move the boost alike: the same number of credits of
// either verdict leaves the same ledger.
func TestConfirmedCreditsBoostLikeUsedOnes(t *testing.T) {
	build := func(verdict string) Ledger {
		var events []Event
		for i := 0; i < 3; i++ {
			turn := "p" + strconv.Itoa(i)
			m := i * 10
			events = append(events, evTurn("s1", turn, m), evShows("s1", turn, "", "prompt", m+1, Item{ID: "m1", Rank: 1}),
				evCredit("s1", turn, "", verdict, m+2, "m1"))
		}
		events = append(events, evTurn("s1", "p9", 100))
		return Replay(events, testParams, at(300))
	}
	used, confirmed := build("used"), build("confirmed")
	p := Params{Weight: 0.1, PriorCredits: 3, PriorMisses: 9, CreditHalfLife: 365 * 24 * time.Hour, MissHalfLife: 90 * 24 * time.Hour}
	if b := confirmed.Boost("m1", p, at(300)); b <= 0 || b != used.Boost("m1", p, at(300)) {
		t.Errorf("confirmed boost %v, used boost %v: want equal and positive", b, used.Boost("m1", p, at(300)))
	}
}

// A briefing page shown first in a declared turn and not credited is
// shown, never a confident miss; credited, it is a credit (decision 0083
// C8).
func TestABriefingPageIsNeverAMiss(t *testing.T) {
	page := BriefingPagePrefix + "billing-1a2b3c4d"
	t0 := time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)
	p := Params{ConfidentRank: 2, TurnTimeout: TurnTimeout}
	turn := func(sess, verdict string, ids ...string) []Event {
		return []Event{
			{Kind: "shows", Session: sess, TS: t0, Path: "briefing", Items: []Item{{ID: page, Rank: 1, RefreshedAt: "2026-11-08T06:00:00Z"}}},
			{Kind: "turn", Session: sess, Turn: "p-1", TS: t0.Add(time.Minute)},
			{Kind: "credit", Session: sess, Turn: "p-1", Verdict: verdict, IDs: ids, TS: t0.Add(2 * time.Minute)},
			{Kind: "stop", Session: sess, Turn: "p-1", Outcome: "declared", TS: t0.Add(3 * time.Minute)},
		}
	}
	// Decided once the session is over (decision 0100 §1).
	if got, _ := Decide(turn("s1", "none"), p, t0.Add(3*time.Hour)); len(got) != 1 || got[0].Outcome != OutcomeShown {
		t.Errorf("declared none: %+v", got)
	}
	if got, _ := Decide(turn("s2", "used", page), p, t0.Add(3*time.Hour)); len(got) != 1 || got[0].Outcome != OutcomeCredit {
		t.Errorf("credited: %+v", got)
	}
}

// A memory a memory_store reply showed is settled, but only a credit of it
// reaches the ledger: shown by stores and never credited, it is not shown
// often and never used (decision 0083 C4).
func TestAStoreShowCountsInTheLedgerOnlyCredited(t *testing.T) {
	var events []Event
	for i := range 12 {
		sess := "s" + strconv.Itoa(i)
		events = append(events, evTurn(sess, "p-1", 10*i), evShows(sess, "p-1", "", PathStore, 10*i+1, Item{ID: "similar", Rank: 1}),
			evCredit(sess, "p-1", "", "none", 10*i+2), evStop(sess, "p-1", "", "declared", 10*i+3))
	}
	events = append(events, evTurn("c", "p-1", 200), evShows("c", "p-1", "", PathStore, 201, Item{ID: "keeper", Rank: 1}),
		evCredit("c", "p-1", "", "used", 202, "keeper"), evStop("c", "p-1", "", "declared", 203))
	now := at(400)
	settled, _ := Decide(events, testParams, now)
	if len(settled) != 13 {
		t.Fatalf("settled %d shows, want all 13: %+v", len(settled), settled)
	}
	l := Fold(append(events, Event{Kind: "settle", TS: now, Settled: settled}), testParams)
	if m, ok := l.Memories["similar"]; ok {
		t.Errorf("never credited, only shown by stores: ledger entry %+v, want none", m)
	}
	if m := l.Memories["keeper"]; m.Shown != 1 || m.Credits <= 0 {
		t.Errorf("credited store show: %+v, want shown 1 and a credit", m)
	}
	if got := Stale(l, 10, now); len(got.NeverUsed) != 0 {
		t.Errorf("never used %v, want none", got.NeverUsed)
	}
	if r := Replay(events, testParams, now); !maps.Equal(r.Memories, l.Memories) {
		t.Errorf("replay %+v, want the live fold %+v", r.Memories, l.Memories)
	}
}

// A memory shown by the prompt recall or the question gate, then again by
// a search, and credited once: the credit attaches to the search's show,
// and the earlier show, though top-ranked in a declared turn, is shown,
// never a confident miss (issue 399). The ledger holds one credit, no miss.
func TestAnEarlierShowOfAMemoryUsedLaterIsNoMiss(t *testing.T) {
	for _, first := range []string{"prompt", "gate"} {
		for _, verdict := range []string{"used", "confirmed"} {
			t.Run(first+"/"+verdict, func(t *testing.T) {
				events := []Event{
					evTurn("s1", "p1", 0),
					evShows("s1", "p1", "", first, 1, Item{ID: "m1", Rank: 1}),
					evShows("s1", "p1", "", "search", 2, Item{ID: "m1", Rank: 1}),
					evCredit("s1", "p1", "", verdict, 3, "m1"),
					evStop("s1", "p1", "", "declared", 4),
					evTurn("s1", "p2", 10),
				}
				got, late := Decide(events, testParams, at(120))
				o := outcomes(got)
				if len(got) != 2 || o[key("s1", "p1", 1, "m1")] != OutcomeShown || o[key("s1", "p1", 2, "m1")] != OutcomeCredit || late != 0 {
					t.Errorf("got %+v late %d, want the %s show shown and the search show credited", got, late, first)
				}
				m := Replay(events, testParams, at(120)).Memories["m1"]
				if m.Shown != 2 || m.Credits != 1 || m.Misses != 0 {
					t.Errorf("ledger entry %+v, want 2 shows, 1 credit, no miss", m)
				}
			})
		}
	}
}

// Only a used or confirmed credit of the show's own session, at or after
// the show, spares it: a top-ranked show credited before it, by another
// session or by another verdict still settles as a confident miss, and a
// credit naming a memory its session never showed is late.
func TestAShowWithNoLaterCreditStillMisses(t *testing.T) {
	events := []Event{
		// Credited in p1, shown again in p2 and not used there.
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "before", Rank: 1}),
		evCredit("s1", "p1", "", "used", 2, "before"),
		evTurn("s1", "p2", 10),
		evShows("s1", "p2", "", "search", 11, Item{ID: "before", Rank: 1}, Item{ID: "wrong", Rank: 2}),
		evCredit("s1", "p2", "", "none", 12),
		evCredit("s1", "p2", "", "wrong", 13, "wrong"),
		evTurn("s1", "p3", 20),
		// Used by another session, which never showed it.
		evTurn("s2", "q1", 0),
		evShows("s2", "q1", "", "gate", 1, Item{ID: "elsewhere", Rank: 1}),
		evCredit("s2", "q1", "", "none", 2),
		evTurn("s2", "q2", 10),
		evTurn("s3", "r1", 5),
		evCredit("s3", "r1", "", "used", 6, "elsewhere"),
	}
	got, late := Decide(events, testParams, at(120))
	want := map[string]string{
		key("s1", "p1", 1, "before"):    OutcomeCredit,
		key("s1", "p2", 11, "before"):   OutcomeMiss,
		key("s1", "p2", 11, "wrong"):    OutcomeMiss,
		key("s2", "q1", 1, "elsewhere"): OutcomeMiss,
	}
	if o := outcomes(got); !maps.Equal(o, want) || late != 1 {
		t.Errorf("got %v late %d, want %v and 1 late", o, late, want)
	}
}

// The used-later rule spares only a show that would otherwise miss: a
// show of a turn its agent never declared stays unknown, though its
// memory is credited in a later turn. And a credit at the show's very
// instant counts as later: it spares the show (issue 399).
func TestUsedLaterKeepsUnknownAndCountsTheShowsInstant(t *testing.T) {
	undeclared := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "m1", Rank: 1}),
		evStop("s1", "p1", "", "undeclared", 2),
		evTurn("s1", "p2", 10),
		evShows("s1", "p2", "", "search", 11, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p2", "", "used", 12, "m1"),
		evTurn("s1", "p3", 20),
	}
	got, _ := Decide(undeclared, testParams, at(120))
	want := map[string]string{key("s1", "p1", 1, "m1"): OutcomeUnknown, key("s1", "p2", 11, "m1"): OutcomeCredit}
	if o := outcomes(got); !maps.Equal(o, want) {
		t.Errorf("undeclared turn: got %v, want %v", o, want)
	}

	// The gate's show and a search's show at the same instant (another
	// turn key), the credit at that instant too: it attaches to the
	// search's show, journaled last.
	sameInstant := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "", "gate", 1, Item{ID: "m1", Rank: 1}),
		evShows("s1", "p1b", "", "search", 1, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "", "used", 1, "m1"),
		evStop("s1", "p1", "", "declared", 2),
		evTurn("s1", "p2", 10),
	}
	got, _ = Decide(sameInstant, testParams, at(120))
	want = map[string]string{key("s1", "p1", 1, "m1"): OutcomeShown, key("s1", "p1b", 1, "m1"): OutcomeCredit}
	if o := outcomes(got); !maps.Equal(o, want) {
		t.Errorf("credit at the show's instant: got %v, want %v", o, want)
	}
}

// A background subagent searches in its parent's turn p1; the pointer
// moves on (a task notification's machine turn p2) before it declares, so
// its credit and its stop are filed under p2. The subagent declared its
// shows all the same (issue 398): a none makes its top-ranked shows
// confident misses, a used credit credits its memory.
func TestASubagentDeclaresAcrossItsParentsTurns(t *testing.T) {
	for _, c := range []struct {
		name   string
		credit Event
		want   map[string]string
	}{
		{"none", evCredit("s1", "p2", "a1", "none", 6), map[string]string{
			key("s1", "p1", 1, "r1"): OutcomeMiss, key("s1", "p1", 1, "r2"): OutcomeMiss, key("s1", "p1", 1, "r3"): OutcomeShown}},
		{"used", evCredit("s1", "p2", "a1", "used", 6, "r2"), map[string]string{
			key("s1", "p1", 1, "r1"): OutcomeMiss, key("s1", "p1", 1, "r2"): OutcomeCredit, key("s1", "p1", 1, "r3"): OutcomeShown}},
	} {
		t.Run(c.name, func(t *testing.T) {
			events := []Event{
				evTurn("s1", "p1", 0),
				evShows("s1", "p1", "a1", "search", 1, Item{ID: "r1", Rank: 1}, Item{ID: "r2", Rank: 2}, Item{ID: "r3", Rank: 3}),
				{Kind: "turn", Session: "s1", Turn: "p2", Machine: true, TS: at(5)},
				c.credit,
				evStop("s1", "p2", "a1", "declared", 7),
			}
			got, _ := Decide(events, testParams, at(40))
			if o := outcomes(got); !maps.Equal(o, c.want) {
				t.Errorf("got %v, want %v", o, c.want)
			}
		})
	}
}

// A subagent's declaration covers only its own shows made before it: a
// credit before a show, another subagent's credit, or the main agent's
// leave the show unknown. The main agent still declares per turn: its
// credit in a later turn does not declare an earlier turn's show.
func TestASubagentsDeclarationIsItsOwnAndComesAfter(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		// a1 credits, then searches again and stops without declaring.
		evCredit("s1", "p1", "a1", "none", 1),
		evShows("s1", "p1", "a1", "search", 2, Item{ID: "after", Rank: 1}),
		evStop("s1", "p1", "a1", "undeclared", 3),
		// a2 and a3 search side by side; only a3 declares.
		evShows("s1", "p1", "a2", "search", 2, Item{ID: "a2top", Rank: 1}),
		evShows("s1", "p1", "a3", "search", 2, Item{ID: "a3top", Rank: 1}),
		{Kind: "turn", Session: "s1", Turn: "p2", Machine: true, TS: at(5)},
		evCredit("s1", "p2", "a3", "none", 6),
		evStop("s1", "p2", "a2", "undeclared", 7),
		evStop("s1", "p2", "a3", "declared", 7),
		// The main agent's show of p1, declared only in p2.
		evShows("s1", "p1", "", "prompt", 1, Item{ID: "main", Rank: 1}),
		evCredit("s1", "p2", "", "none", 8),
		// The main agent's declaration declares no subagent's show.
		evShows("s1", "p2", "a4", "search", 6, Item{ID: "a4top", Rank: 1}),
		evStop("s1", "p2", "a4", "undeclared", 9),
		evTurn("s1", "p3", 10),
	}
	got, _ := Decide(events, testParams, at(60))
	want := map[string]string{
		key("s1", "p1", 2, "after"): OutcomeUnknown,
		key("s1", "p1", 2, "a2top"): OutcomeUnknown,
		key("s1", "p1", 2, "a3top"): OutcomeMiss,
		key("s1", "p1", 1, "main"):  OutcomeUnknown,
		key("s1", "p2", 6, "a4top"): OutcomeUnknown,
	}
	if o := outcomes(got); !maps.Equal(o, want) {
		t.Errorf("got %v, want %v", o, want)
	}
}

// A subagent's show waits for its own stop, after it, whatever turns its
// parent begins meanwhile: a stop before the show (a block it went on
// from), a blocked stop after it (its credit may follow seconds later),
// the main agent's stop or a later turn do not end it. With no stop it
// settles once OpenTurnLimit old.
func TestASubagentsShowWaitsForItsOwnStop(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		evStop("s1", "p1", "a1", "blocked", 1),
		evShows("s1", "p1", "a1", "search", 2, Item{ID: "open", Rank: 1}),
		evStop("s1", "p1", "", "declared", 3),
		evShows("s1", "p1", "a2", "search", 2, Item{ID: "done", Rank: 1}),
		evTurn("s1", "p2", 5),
		evStop("s1", "p2", "a2", "undeclared", 8),
		evShows("s1", "p2", "a3", "search", 6, Item{ID: "held", Rank: 1}),
		evStop("s1", "p2", "a3", "blocked", 7),
	}
	decided := func(m int) []string {
		got, _ := Decide(events, testParams, at(m))
		var ids []string
		for _, s := range got {
			ids = append(ids, s.ID)
		}
		slices.Sort(ids)
		return ids
	}
	if got := decided(40); !slices.Equal(got, []string{"done"}) {
		t.Errorf("40 min: decided %v, want done only", got)
	}
	if got := decided(127); !slices.Equal(got, []string{"done", "held", "open"}) {
		t.Errorf("2 h: decided %v, want all three", got)
	}
}

// A subagent's credit and stop at its show's very instant declare it and
// end its turn: "at or after" holds at equal times.
func TestASubagentsCreditAndStopAtTheShowsInstant(t *testing.T) {
	events := []Event{
		evTurn("s1", "p1", 0),
		evShows("s1", "p1", "a1", "search", 2, Item{ID: "m1", Rank: 1}),
		evCredit("s1", "p1", "a1", "none", 2),
		evStop("s1", "p1", "a1", "declared", 2),
	}
	got, _ := Decide(events, testParams, at(40))
	if o := outcomes(got); len(got) != 1 || o[key("s1", "p1", 2, "m1")] != OutcomeMiss {
		t.Errorf("got %+v, want m1 settled a confident miss", got)
	}
}
