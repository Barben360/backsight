package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/session"
)

// belowFloorRecalls is the journal's records of what prompt recalls'
// floors cut.
func belowFloorRecalls(evs []feedback.Event) []feedback.Event {
	var out []feedback.Event
	for _, e := range eventsOf(evs, feedback.KindRecall) {
		if e.Path == "prompt" && slices.Contains(e.Flags, feedback.FlagBelowFloor) {
			out = append(out, e)
		}
	}
	return out
}

// recallCalls is how many recall requests the fake server answered, and
// the bank calls that were something else.
func recallCalls() (n int, others []string) {
	for _, c := range bankCalls {
		if strings.HasSuffix(c, "/memories/recall") {
			n++
		} else {
			others = append(others, c)
		}
	}
	return n, others
}

// A prompt recall the floor cut whole says what it cut (issue 401): top
// stays 0, best_below is the best score cut, near_floor counts those in
// [0.3, floor), 0.3 included; the three best cut candidates are journaled
// as a recall record of path prompt, flagged below_floor, ids and scores
// only, and no show. All of it from the answers the recall had: no other
// server call. A candidate already seen or muted could not have been
// injected anyway, nor could a hidden one: they are left out of all of it. A paused session, or
// feedback off, journals nothing.
func TestPromptRecallRecordsWhatTheFloorCut(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.45, 0.35, 0.3, 0.29, 0.1)
	prompt(t, home, "s1", longPrompt)
	ev := lastPrompt(t, home)
	if ev["decision"] != "recall" || ev["empty"] != "below_floor" || ev["top"] != float64(0) || ev["best_below"] != 0.45 || ev["near_floor"] != float64(3) {
		t.Errorf("event %v", ev)
	}
	evs := journalEvents(t, home)
	if shows := eventsOf(evs, "shows"); len(shows) != 0 {
		t.Errorf("a cut candidate was journaled as shown: %+v", shows)
	}
	cut := belowFloorRecalls(evs)
	if len(cut) != 1 {
		t.Fatalf("below-floor records %+v", cut)
	}
	turns := eventsOf(evs, "turn")
	if len(turns) == 0 || cut[0].Turn == "" || cut[0].Turn != turns[len(turns)-1].Turn || cut[0].Session != "s1" {
		t.Errorf("record %+v under turn %+v", cut[0], turns)
	}
	if raw, _ := json.Marshal(cut[0].Items); string(raw) != `[{"id":"m1","reranker":0.45},{"id":"m2","reranker":0.35},{"id":"m3","reranker":0.3}]` {
		t.Errorf("items %s", raw)
	}
	n, others := recallCalls()
	if n != 2 || len(others) != 0 {
		t.Errorf("%d recall calls (one per scope wanted), other calls %v", n, others)
	}

	// Nothing cut: neither key, nor a record.
	home = hookHome(t)
	recallAnswer = hits(0.9)
	prompt(t, home, "s1", longPrompt)
	ev = lastPrompt(t, home)
	_, best := ev["best_below"]
	_, near := ev["near_floor"]
	if ev["injected"] != float64(1) || best || near {
		t.Errorf("nothing cut: event %v", ev)
	}
	if cut := belowFloorRecalls(journalEvents(t, home)); len(cut) != 0 {
		t.Errorf("nothing cut, yet %+v", cut)
	}

	// Seen (m1) and muted (m2, shown too often lately) candidates are no
	// cut ones.
	home = hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Seen = []string{"m1"}; return nil })
	sticky := session.Sticky{Path: filepath.Join(pathsOf(home).State, "sticky.json"), Locks: pathsOf(home).LocksDir()}
	for range 5 {
		_ = sticky.Record([]string{"m2"}, time.Now().Add(-time.Hour), 24*time.Hour)
	}
	recallAnswer = hits(0.45, 0.4, 0.29)
	prompt(t, home, "s1", longPrompt)
	if ev := lastPrompt(t, home); ev["best_below"] != 0.29 || ev["near_floor"] != nil {
		t.Errorf("seen and muted: event %v", ev)
	}
	if cut := belowFloorRecalls(journalEvents(t, home)); len(cut) != 1 || itemsText(cut[0].Items) != "m3:0:0.29" {
		t.Errorf("seen and muted: records %+v", cut)
	}

	// Hidden (m1), with no hit left to ask the ledger about: no cut one
	// either.
	home = hookHome(t)
	journalIn(t, home, feedback.Event{Kind: feedback.KindHide, TS: time.Now().Add(-time.Hour), IDs: []string{"m1"}, Verdict: "wrong"})
	recallAnswer = hits(0.45, 0.35)
	prompt(t, home, "s1", longPrompt)
	if ev := lastPrompt(t, home); ev["best_below"] != 0.35 || ev["near_floor"] != float64(1) {
		t.Errorf("hidden: event %v", ev)
	}
	if cut := belowFloorRecalls(journalEvents(t, home)); len(cut) != 1 || itemsText(cut[0].Items) != "m2:0:0.35" {
		t.Errorf("hidden: records %+v", cut)
	}

	// A paused session: the event still says it, the journal holds nothing.
	home = hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Paused = true; return nil })
	recallAnswer = hits(0.45)
	prompt(t, home, "s1", longPrompt)
	if ev := lastPrompt(t, home); ev["best_below"] != 0.45 {
		t.Errorf("paused: event %v", ev)
	}
	if evs := journalEvents(t, home); len(belowFloorRecalls(evs)) != 0 {
		t.Errorf("a paused session journaled %+v", evs)
	}

	// Feedback off: the event still says it, the journal holds nothing.
	home = hookHome(t)
	appendConfig(t, home, "[feedback]\nenabled = false")
	recallAnswer = hits(0.45)
	prompt(t, home, "s1", longPrompt)
	if ev := lastPrompt(t, home); ev["best_below"] != 0.45 || ev["near_floor"] != float64(1) {
		t.Errorf("feedback off: event %v", ev)
	}
	if evs := journalEvents(t, home); len(belowFloorRecalls(evs)) != 0 {
		t.Errorf("feedback off journaled %+v", evs)
	}
}

// A recall above the floor injects the very block it did without the cut
// candidates beside it; they are recorded apart, the shown memory alone
// journaled as a show.
func TestPromptRecallAboveTheFloorInjectsTheSameBlock(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	alone := prompt(t, home, "s1", longPrompt).Specific.Context

	home = hookHome(t)
	recallAnswer = hits(0.9, 0.29)
	with := prompt(t, home, "s1", longPrompt).Specific.Context
	if with == "" || with != alone {
		t.Errorf("the block changed with a cut candidate beside it:\n%s\n--- without it:\n%s", with, alone)
	}
	ev := lastPrompt(t, home)
	if ev["top"] != 0.9 || ev["best_below"] != 0.29 || ev["near_floor"] != nil {
		t.Errorf("event %v (0.29 is under the near band)", ev)
	}
	evs := journalEvents(t, home)
	shows := eventsOf(evs, "shows")
	if len(shows) != 1 || itemsText(shows[0].Items) != "m1:1:0.9" {
		t.Errorf("shows %+v", shows)
	}
	if cut := belowFloorRecalls(evs); len(cut) != 1 || itemsText(cut[0].Items) != "m2:0:0.29" {
		t.Errorf("below-floor records %+v", cut)
	}
}

// A cut candidate was never put in front of the agent: memory_credit
// refuses it as not shown, the end of the turn does not ask about it, and
// a settle never counts it, as a show or a miss. The memory shown beside
// it is all three.
func TestACutCandidateIsNoShow(t *testing.T) {
	cs, home := creditSession(t)
	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	recallAnswer = `[{"id":"` + creditB + `","text":"Proj ships on Tuesdays.","type":"observation","tags":["project:proj"],"scores":{"reranker":0.9}},
		{"id":"` + creditA + `","text":"Proj once shipped on Fridays.","type":"observation","tags":["project:proj"],"scores":{"reranker":0.42}}]`
	fire(t, "user-prompt-submit", map[string]any{"session_id": "S", "prompt": longPrompt, "cwd": cwd})
	evs := journalEvents(t, home)
	cut := belowFloorRecalls(evs)
	if len(cut) != 1 || itemsText(cut[0].Items) != creditA+":0:0.42" || cut[0].Session != "S" {
		t.Fatalf("below-floor records %+v", cut)
	}
	if out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"aaaaaaaa"}}); !isErr || !strings.Contains(out, "aaaaaaaa: not shown in this session") {
		t.Errorf("a cut candidate credited: %v %s", isErr, out)
	}
	if out, isErr := call(t, cs, "memory_credit", map[string]any{"ids": []string{"bbbbbbbb"}}); isErr {
		t.Errorf("the memory shown is refused: %s", out)
	}
	check := feedback.CheckTurn(evs, "S", cut[0].Turn, "", false)
	var asked []string
	for _, s := range check.Shown {
		asked = append(asked, s.ID)
	}
	if !slices.Equal(asked, []string{creditB}) {
		t.Errorf("the end of the turn asks about %v", asked)
	}
	settled, _ := feedback.Decide(evs, feedback.Params{ConfidentRank: 2}, time.Now().Add(3*time.Hour))
	var ids []string
	for _, s := range settled {
		ids = append(ids, s.ID)
	}
	if !slices.Equal(ids, []string{creditB}) {
		t.Errorf("settled %+v", settled)
	}
}
