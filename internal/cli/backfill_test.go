package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/testtool"
)

// oldSession writes a transcript with one turn and, optionally, an
// explicit save made through the reference plugin.
func oldSession(t *testing.T, home, sid string, at time.Time, withSave bool) {
	t.Helper()
	p := filepath.Join(home, ".claude", "projects", "-home-u-billing", sid+".jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	ts := at.UTC().Format(time.RFC3339)
	lines := `{"type":"user","uuid":"` + sid + `-u1","sessionId":"` + sid + `","cwd":"` + testtool.JSONPath(filepath.Join(home, "billing")) + `","timestamp":"` + ts + `","message":{"role":"user","content":"We keep PostgreSQL 16 for billing."}}` + "\n"
	if withSave {
		lines += `{"type":"assistant","uuid":"` + sid + `-a1","sessionId":"` + sid + `","cwd":"` + testtool.JSONPath(filepath.Join(home, "billing")) + `","timestamp":"` + ts + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"mcp__hindsight__hindsight_ingest_document","input":{"title":"Décision : PostgreSQL 16","content":"Index partiels requis."}}]}}` + "\n"
	}
	if err := os.WriteFile(p, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fastBackfill(t *testing.T) {
	t.Helper()
	oldPoll, oldFinal, oldTick := backfillPoll, finalQueueWait, tickQueueWait
	backfillPoll, finalQueueWait, tickQueueWait = time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { backfillPoll, finalQueueWait, tickQueueWait = oldPoll, oldFinal, oldTick; llmInput.Store(0) })
}

func TestBackfillPlanSendsNothing(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
	before := retained.Load()
	code, out, _ := run(t, "retain", "backfill", "--plan", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	p := env.Data.Plan
	if code != output.OK || p.Send != 1 || p.Notes != 1 || p.Estimate.Cost <= 0 || p.MaxCost < 1.49*p.Estimate.Cost || p.MaxCost > 1.51*p.Estimate.Cost ||
		p.Estimate.Chars == 0 || p.Currency != "USD" || retained.Load() != before {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestBackfillSendsOldestFirstWithNotesThenNothing(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "newer", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "older", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
	before := retained.Load()
	code, out, errOut := run(t, "retain", "backfill", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != output.OK || !env.Data.Finished || env.Data.Done != 2 || env.Data.Total != 2 || len(env.Data.Results) != 2 || env.Data.Results[0].Session != "older" {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	if got := retained.Load() - before; got != 3 { // two sessions + one replayed note
		t.Errorf("retained %d items, want 3", got)
	}
	note := false
	for _, tags := range retainedTags {
		if strings.Contains(tags, "source:note") {
			note = strings.Contains(tags, "kind:decision") && strings.Contains(tags, "project:billing")
		}
	}
	if !note {
		t.Errorf("the replayed note lost its kind or project: %v", retainedTags)
	}
	before = retained.Load()
	code, out, _ = run(t, "retain", "backfill")
	if code != output.OK || !strings.Contains(out, "0 session(s) to send (2 already sent") || retained.Load() != before {
		t.Errorf("a second real run must send nothing (no session, no note): exit %d, %d items\n%s", code, retained.Load()-before, out)
	}
}

func TestBackfillStopsAtTheBudgetAndResumes(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	// Each accepted item costs 10M input tokens ($3.00 at the peak price) on the fake bank.
	llmPerRetain.Store(10_000_000)
	t.Cleanup(func() { llmPerRetain.Store(0) })
	before := retained.Load()
	code, out, _ := run(t, "retain", "backfill", "--max-cost", "0.5")
	if code != output.Partial || !strings.Contains(out, "paused: budget") || retained.Load() != before+1 {
		t.Fatalf("exit %d, retained %d\n%s", code, retained.Load()-before, out)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if st.Backfill == nil || st.Backfill.Paused != "budget" || len(st.Backfill.Sessions) != 1 || st.Backfill.SpentCost < 2.99 {
		t.Errorf("state %+v", st.Backfill)
	}
	// A plain rerun does not grant a new cap.
	if code, _, errOut := run(t, "retain", "backfill"); code != output.Partial || !strings.Contains(errOut, "higher --max-cost") || retained.Load() != before+1 {
		t.Errorf("a plain rerun after a budget pause must stay paused and say how to resume: exit %d, %q", code, errOut)
	}
	code, out, _ = run(t, "retain", "backfill", "--max-cost", "50")
	if code != output.OK || !strings.Contains(out, "finished") || retained.Load() != before+2 {
		t.Errorf("resume: exit %d\n%s", code, out)
	}
}

// Flash's price is known, so a cap in USD holds: each accepted item costs 10M
// input tokens, 2.10 USD.
func TestBackfillMaxCostStopsOnFlashsKnownPrice(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	llmPerRetain.Store(10_000_000)
	t.Cleanup(func() { llmPerRetain.Store(0) })
	before := retained.Load()
	code, out, errOut := run(t, "retain", "backfill", "--max-cost", "2", "--allow-preview")
	if code != output.Partial || !strings.Contains(out, "paused: budget") || retained.Load() != before+1 {
		t.Fatalf("exit %d, retained %d\n%s%s", code, retained.Load()-before, out, errOut)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if st.Backfill == nil || st.Backfill.SpentCost < 2.09 || st.Backfill.SpentCost > 2.11 || len(st.Backfill.Sessions) != 1 {
		t.Errorf("state %+v", st.Backfill)
	}
}

func TestBackfillRefusesTheSubscriptionLane(t *testing.T) {
	home := devInstall(t, true)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, append(raw, []byte("[llm]\nprovider = \"claude-code\"\nmodel = \"claude-haiku-5-5\"\n")...), 0o600)
	if code, _, errOut := run(t, "retain", "backfill"); code != output.Usage || !strings.Contains(errOut, "--allow-subscription") {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

func TestBackfillFilters(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "sep", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "oct", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), false)
	_, out, _ := run(t, "retain", "backfill", "--plan", "--since", "2026-10-01")
	if !strings.Contains(out, "1 session(s) to send") {
		t.Errorf("--since: %s", out)
	}
	_, out, _ = run(t, "retain", "backfill", "--plan", "--project", "other")
	if !strings.Contains(out, "0 session(s) to send") {
		t.Errorf("--project: %s", out)
	}
	if code, _, _ := run(t, "retain", "backfill", "--plan", "--since", "01/10/2026"); code != output.Usage {
		t.Errorf("bad date: exit %d", code)
	}
}

func TestJobsTickContinuesABackfill(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	old := tickBackfillLimit
	tickBackfillLimit = 1
	t.Cleanup(func() { tickBackfillLimit = old })
	for i, sid := range []string{"x1", "x2"} {
		oldSession(t, home, sid, time.Date(2026, 9, 20+i, 9, 0, 0, 0, time.UTC), false)
	}
	d := pathsOf(home)
	queue := []string{filepath.Join(home, ".claude", "projects", "-home-u-billing", "x1.jsonl"), filepath.Join(home, ".claude", "projects", "-home-u-billing", "x2.jsonl")}
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 2, MaxCost: 10, Currency: "USD", StartDay: time.Now().UTC().Format("2006-01-02"), Paused: "budget", Sessions: queue}
		return nil
	})
	if _, out, _ := run(t, "jobs", "tick"); strings.Contains(out, ", backfill ") || retained.Load() != 0 {
		t.Fatalf("a tick continued a paused backfill: %s", out)
	}
	_ = state.Update(d, "test", func(s *state.State) error { s.Backfill.Paused = ""; return nil })
	for i, want := range []string{"backfill 1/2", "backfill 2/2"} {
		_, out, _ := run(t, "jobs", "tick")
		if !strings.Contains(out, want) || retained.Load() != int64(i+1) {
			t.Errorf("tick %d: retained %d\n%s", i+1, retained.Load(), out)
		}
	}
}

// A queued session that waits on its fold's target lets the others go
// first and keeps its place in the queue, with its saves, for a later run;
// a tick's limit counts it, so that many of them cost a tick no more.
func TestBackfillLeavesASessionInDoubtForLater(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	old := tickBackfillLimit
	tickBackfillLimit = 2
	t.Cleanup(func() { tickBackfillLimit = old })
	vault, shop := mkdir(t, home, "src", "vault"), mkdir(t, home, "shop")
	recordRoot(t, home, "v1", "vault", vault)
	putDir(t, vault, "retain = [\n")
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
	var queue []string
	for i, sid := range []string{"w1", "w2", "x3"} {
		oldSession(t, home, sid, time.Date(2026, 9, 20+i, 9, 0, 0, 0, time.UTC), sid == "w1")
		queue = append(queue, filepath.Join(home, ".claude", "projects", "-home-u-billing", sid+".jsonl"))
	}
	raw, _ := os.ReadFile(queue[2])
	_ = os.WriteFile(queue[2], []byte(strings.ReplaceAll(string(raw), testtool.JSONPath(filepath.Join(home, "billing")), testtool.JSONPath(shop))), 0o600)
	d := pathsOf(home)
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 3, MaxCost: 10, Currency: "USD", StartDay: now().UTC().Format("2006-01-02"), Sessions: queue}
		return nil
	})
	left := func() string {
		st, _ := state.Load(d.StateFile())
		var ids []string
		for _, p := range st.Backfill.Sessions {
			ids = append(ids, strings.TrimSuffix(filepath.Base(p), ".jsonl"))
		}
		return strings.Join(ids, " ")
	}
	from := len(retainedDocIDs)
	run(t, "jobs", "tick")
	if got := left(); got != "x3 w1 w2" || len(retainedDocIDs) != from {
		t.Fatalf("a tick's two sessions wait: queue %q, sent %v", got, retainedDocIDs[from:])
	}
	run(t, "jobs", "tick")
	if got := left(); got != "w2 w1" || !slices.Equal(retainedDocIDs[from:], []string{"conversation:x3"}) {
		t.Errorf("the next tick: queue %q, sent %v", got, retainedDocIDs[from:])
	}
	code, _, errText := run(t, "retain", "backfill")
	if code != output.Partial || !strings.Contains(errText, "2 session(s) wait") || !strings.Contains(errText, ".backsight.toml") {
		t.Errorf("exit %d: %s", code, errText)
	}
	// Only sessions waiting on a fold are left: they hold no import back,
	// and doctor says why they wait.
	appendConfig(t, home, "[llm]\nprice_input = 1.0\nprice_output = 2.0")
	if code, _, errText := run(t, "import", importTree(t, map[string]string{"a.md": "alpha"}), "--project", "shop"); code != 0 {
		t.Fatalf("import: exit %d %s", code, errText)
	}
	if _, out, _ := run(t, "import", "list"); strings.Contains(out, "past sessions") {
		t.Errorf("import list:\n%s", out)
	}
	run(t, "jobs", "tick")
	if got := importDocs(); len(got) != 1 {
		t.Errorf("an import behind sessions that wait on a fold: sent %v", got)
	}
	_, text, _ := run(t, "doctor")
	if !strings.Contains(text, "2 queued session(s) wait: their project is folded into one that may be kept out of memory on this PC") || strings.Contains(text, "backfill in progress") {
		t.Errorf("doctor:\n%s", text)
	}
	_ = os.Remove(filepath.Join(vault, ".backsight.toml"))
	from = len(retainedDocIDs)
	if code, _, errText := run(t, "retain", "backfill"); code != 0 {
		t.Errorf("exit %d: %s", code, errText)
	}
	got := slices.Sorted(slices.Values(retainedDocIDs[from:]))
	got = slices.DeleteFunc(got, func(id string) bool { return strings.HasPrefix(id, "import:") })
	if len(got) != 3 || !slices.Equal(got[:2], []string{"conversation:w1", "conversation:w2"}) || !strings.HasPrefix(got[2], "note:") || left() != "" {
		t.Errorf("settled: queue %q, sent %v", left(), got)
	}
}

// A session marked as waiting on a fold that stops for another reason
// holds imports back again: only a fold's wait lets them by.
func TestBackfillDropsTheFoldMarkOfASessionThatStopsOtherwise(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "x1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	path := filepath.Join(home, ".claude", "projects", "-home-u-billing", "x1.jsonl")
	d := pathsOf(home)
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 1, MaxCost: 10, Currency: "USD", StartDay: now().UTC().Format("2006-01-02"), Sessions: []string{path},
			FoldWaits: map[string]string{path: "a namesake is excluded"}}
		return nil
	})
	retainStatus.Store(http.StatusServiceUnavailable)
	t.Cleanup(func() { retainStatus.Store(0) })
	if code, _, errText := run(t, "retain", "backfill"); code != output.Partial {
		t.Fatalf("exit %d: %s", code, errText)
	}
	st, _ := state.Load(d.StateFile())
	if b := st.Backfill; len(b.Sessions) != 1 || len(b.FoldWaits) != 0 || !b.Blocks() {
		t.Errorf("%+v", b)
	}
}

// Backfill waits for the server's queue before each session.
func TestBackfillWaitsForTheQueue(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "q1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	queued.Store(int64(backfillQueueLimit) + 5) // pending drains by one per poll
	processing.Store(1)                         // counted too: the wait ends at limit-1 pending
	before := retained.Load()
	run(t, "retain", "backfill")
	if retained.Load() != before+1 || len(queueAtRetain) != 1 || queueAtRetain[0] > int64(backfillQueueLimit) {
		t.Errorf("sent %d, queue seen by the retain %v (limit %d)", retained.Load()-before, queueAtRetain, backfillQueueLimit)
	}
}

// Spend the bank had before the backfill started is not billed to it.
func TestBackfillBaselineExcludesEarlierSpend(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	llmInput.Store(50_000_000) // $7 of earlier work today
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	code, out, _ := run(t, "retain", "backfill", "--max-cost", "0.5", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != output.OK || !env.Data.Finished || env.Data.Spent != 0 {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestBackfillRefusesToStartWithoutUsage(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	statsDown.Store(true)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	before := retained.Load()
	if code, _, errOut := run(t, "retain", "backfill"); code != output.Blocked || !strings.Contains(errOut, "spending cap") || retained.Load() != before {
		t.Errorf("exit %d: %s", code, errOut)
	}
}

// A measurement failure mid-run pauses instead of sending uncapped.
func TestBackfillPausesWhenMeasurementFails(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	statsFailAfter.Store(2) // the baseline and the check before "a" work, the check before "b" fails
	code, out, _ := run(t, "retain", "backfill", "--json")
	st, _ := state.Load(pathsOf(home).StateFile())
	if code != output.Partial || st.Backfill == nil || st.Backfill.Paused != "measure" || retained.Load() != 1 {
		t.Errorf("exit %d, retained %d\n%s", code, retained.Load(), out)
	}
}

// A server failure mid-run pauses and keeps the session queued.
func TestBackfillServerFailureKeepsTheSession(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	failRetains.Store(1) // the second retain gets HTTP 500
	code, _, _ := run(t, "retain", "backfill")
	st, _ := state.Load(pathsOf(home).StateFile())
	if code != output.Partial || st.Backfill.Paused != "server" || len(st.Backfill.Sessions) != 1 || st.Backfill.Done != 1 ||
		!strings.HasSuffix(st.Backfill.Sessions[0], "b.jsonl") {
		t.Errorf("exit %d, state %+v", code, st.Backfill)
	}
	failRetains.Store(0)
	if code, out, _ := run(t, "retain", "backfill"); code != output.OK || !strings.Contains(out, "finished") {
		t.Errorf("resume after the server is back: exit %d\n%s", code, out)
	}
}

func TestBackfillTokenCapForUnpricedModels(t *testing.T) {
	home := devInstall(t, true)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	pointAt(t, home, fakeHindsight(t))
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, append(raw, []byte("[llm]\nprovider = \"ollama\"\nmodel = \"qwen3:8b\"\n")...), 0o600)
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	if code, _, errOut := run(t, "retain", "backfill", "--max-cost", "1"); code != output.Usage || !strings.Contains(errOut, "--max-tokens") {
		t.Errorf("--max-cost without a price: exit %d: %s", code, errOut)
	}
	llmPerRetain.Store(5000)
	code, out, _ := run(t, "retain", "backfill", "--max-tokens", "1000")
	if code != output.Partial || !strings.Contains(out, "paused: budget") || retained.Load() != 1 {
		t.Errorf("exit %d, retained %d\n%s", code, retained.Load(), out)
	}
}

// Explicit saves of an opted-out session are never replayed.
func TestBackfillOptedOutSessionSendsNoNotes(t *testing.T) {
	home := devInstall(t, true)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	pointAt(t, home, fakeHindsight(t))
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, append(raw, []byte("[privacy]\nexclude_paths = ["+testtool.TOMLStr(filepath.Join(home, "billing"))+"]\n")...), 0o600)
	fastBackfill(t)
	oldSession(t, home, "secret", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
	_, out, _ := run(t, "retain", "backfill", "--plan", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if env.Data.Plan.OptedOut != 1 || env.Data.Plan.Notes != 0 || env.Data.Plan.Send != 0 {
		t.Errorf("plan %+v", env.Data.Plan)
	}
	run(t, "retain", "backfill")
	if retained.Load() != 0 {
		t.Errorf("an opted-out session leaked %d items", retained.Load())
	}
}

// Each explicit save is its own document and extraction: the plan adds a
// per-note estimate, for sessions to send and for sessions already sent.
func TestBackfillPlanEstimatesEachNote(t *testing.T) {
	estimate := func(withSave, sent bool) retain.Estimate {
		home := devInstall(t, true)
		pointAt(t, home, fakeHindsight(t))
		fastBackfill(t)
		oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), withSave)
		if sent {
			run(t, "retain", "flush", "--session", "s1")
		}
		_, out, _ := run(t, "retain", "backfill", "--plan", "--json")
		var env struct {
			Data backfillResult `json:"data"`
		}
		_ = json.Unmarshal([]byte(out), &env)
		return env.Data.Plan.Estimate
	}
	prices := retain.PricesFor("deepseek-v4-flash", 0, 0, 0, "")
	note := retain.EstimateSession(int64(len("Index partiels requis.")), prices)
	// the save's tool-use line also adds a few turn characters
	if got, base := estimate(true, false), estimate(false, false); got.InputTokens < base.InputTokens+note.InputTokens || got.InputTokens > base.InputTokens+note.InputTokens+100 {
		t.Errorf("session to send: input %d, want %d + note %d", got.InputTokens, base.InputTokens, note.InputTokens)
	}
	// the note's content also carries its title
	if got := estimate(true, true); got.InputTokens < note.InputTokens || got.InputTokens > note.InputTokens+50 {
		t.Errorf("notes only: input %d, want the note's %d", got.InputTokens, note.InputTokens)
	}
}

// A session already sent that holds explicit saves is queued for them.
func TestBackfillReplaysNotesOfSentSessions(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "live", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
	run(t, "retain", "flush", "--session", "live")
	_, out, _ := run(t, "retain", "backfill", "--plan", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if env.Data.Plan.NotesOnly != 1 || env.Data.Plan.Notes != 1 || env.Data.Plan.Send != 0 {
		t.Fatalf("plan %+v", env.Data.Plan)
	}
	before := retained.Load()
	run(t, "retain", "backfill")
	if retained.Load() != before+1 {
		t.Errorf("want the note only, got %d items", retained.Load()-before)
	}
}

// Other filters build a new queue; the spend so far still counts.
func TestBackfillFilterChangeKeepsTheSpend(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "sep", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "oct", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), false)
	llmPerRetain.Store(10_000_000)
	run(t, "retain", "backfill", "--max-cost", "1") // pauses after "sep" ($1.40)
	code, _, _ := run(t, "retain", "backfill", "--since", "2026-10-01", "--max-cost", "1")
	st, _ := state.Load(pathsOf(home).StateFile())
	if code != output.Partial || st.Backfill.Paused != "budget" || st.Backfill.SpentCost < 2.99 {
		t.Errorf("exit %d, state %+v", code, st.Backfill)
	}
}

func TestBackfillProjectsDir(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	other := filepath.Join(home, "other-profile", "projects")
	p := filepath.Join(other, "-x", "o1.jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, []byte(`{"type":"user","uuid":"o1-u","sessionId":"o1","cwd":"`+testtool.JSONPath(filepath.Join(home, "x"))+`","timestamp":"2026-09-20T09:00:00Z","message":{"role":"user","content":"from another profile"}}`+"\n"), 0o600)
	_, out, _ := run(t, "retain", "backfill", "--plan", "--projects-dir", other)
	if !strings.Contains(out, "1 session(s) to send") {
		t.Errorf("%s", out)
	}
}

// Ctrl-C pauses the backfill so that ticks do not continue it.
func TestBackfillInterruptPauses(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	d := pathsOf(home)
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 1, MaxCost: 10, Currency: "USD", StartDay: "2026-10-24",
			Sessions: []string{filepath.Join(home, ".claude", "projects", "-home-u-billing", "a.jsonl")}}
		return nil
	})
	generation := sendsGeneration(d)
	cfg, sec, _ := loadServerConfig()
	f, _ := newFlusher(d, home, cfg, sec, generation, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := runBackfill(ctx, f, d, cfg, retain.PricesFor(cfg.LLM.Model, 0, 0, 0, "USD"), false, nil)
	st, _ := state.Load(d.StateFile())
	if err == nil || st.Backfill.Paused != "interrupted" || retained.Load() != 0 {
		t.Errorf("%v %+v", err, st.Backfill)
	}
	if _, out, _ := run(t, "jobs", "tick"); strings.Contains(out, ", backfill ") || retained.Load() != 0 {
		t.Errorf("a tick continued an interrupted backfill: %s", out)
	}
}

// While another backfill runs, a new invocation changes nothing in the
// state: the running one would write its old cap back (M1 review).
func TestBackfillBusyLeavesTheStateAlone(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	d := pathsOf(home)
	l, err := state.TryAcquire(filepath.Join(d.LocksDir(), "job-backfill.lock"), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	code, _, _ := run(t, "retain", "backfill", "--max-cost", "1")
	st, _ := state.Load(d.StateFile())
	if code != output.Blocked || st.Backfill != nil {
		t.Errorf("exit %d, state backfill %+v", code, st.Backfill)
	}
}

// Without a test override, one tick sends at most three backfill sessions
// (decision 0051).
func TestJobsTickSendsThreeBackfillSessions(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	var queue []string
	for i := 0; i < 4; i++ {
		sid := "y" + strconv.Itoa(i)
		oldSession(t, home, sid, time.Date(2026, 9, 20+i, 9, 0, 0, 0, time.UTC), false)
		queue = append(queue, filepath.Join(home, ".claude", "projects", "-home-u-billing", sid+".jsonl"))
	}
	_ = state.Update(pathsOf(home), "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 4, MaxCost: 10, Currency: "USD", StartDay: time.Now().UTC().Format("2006-01-02"), Sessions: queue}
		return nil
	})
	if _, out, _ := run(t, "jobs", "tick"); !strings.Contains(out, "backfill 3/4") || retained.Load() != 3 {
		t.Errorf("retained %d\n%s", retained.Load(), out)
	}
}

func TestBackfillQueueLeavesTheSendingToTick(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	before := retained.Load()
	code, out, _ := run(t, "retain", "backfill", "--queue", "--json")
	if code != output.OK || !strings.Contains(out, `"queued": true`) || retained.Load() != before {
		t.Fatalf("--queue must send nothing: exit %d, %d sent\n%s", code, retained.Load()-before, out)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if st.Backfill == nil || len(st.Backfill.Sessions) != 2 || st.Backfill.MaxCost <= 0 {
		t.Fatalf("not queued with its cap: %+v", st.Backfill)
	}
	if code, _, errOut := run(t, "jobs", "tick"); code != output.OK || retained.Load() != before+2 {
		t.Errorf("tick did not send the queued backfill: exit %d, %d sent %s", code, retained.Load()-before, errOut)
	}
}

// A queued transcript that is gone (Claude Code's cleanup, a moved profile)
// and a session live retain took over with its saves replayed leave the
// queue as done: they no longer hold the sessions behind them.
func TestJobsTickDropsGoneAndSettledSessions(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	dir := filepath.Join(home, ".claude", "projects", "-home-u-billing")
	oldSession(t, home, "live", time.Date(2026, 9, 19, 9, 0, 0, 0, time.UTC), false)
	run(t, "retain", "flush", "--session", "live")
	d := pathsOf(home)
	if err := retain.MarkNotesReplayed(d.CursorsDir(), "live"); err != nil {
		t.Fatal(err)
	}
	oldSession(t, home, "x1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	queue := []string{filepath.Join(dir, "gone.jsonl"), filepath.Join(dir, "live.jsonl"), filepath.Join(dir, "x1.jsonl")}
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 3, MaxCost: 10, Currency: "USD", StartDay: time.Now().UTC().Format("2006-01-02"), Sessions: queue}
		return nil
	})
	before := retained.Load()
	_, out, _ := run(t, "jobs", "tick")
	st, _ := state.Load(d.StateFile())
	if !strings.Contains(out, "backfill 3/3") || retained.Load() != before+1 || st.Backfill == nil || len(st.Backfill.Sessions) != 0 {
		t.Errorf("retained %d, state %+v\n%s", retained.Load()-before, st.Backfill, out)
	}
}

// The budget also counts live retain's spend: a budget pause holding only
// sessions live retain took over, whose saves are all that is left to
// send, is lifted by the next tick and the saves go out.
func TestJobsTickLiftsABudgetPauseHoldingOnlySaves(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "live", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
	run(t, "retain", "flush", "--session", "live")
	d := pathsOf(home)
	queue := []string{filepath.Join(home, ".claude", "projects", "-home-u-billing", "live.jsonl")}
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 1, MaxCost: 0.01, Currency: "USD", StartDay: time.Now().UTC().Format("2006-01-02"), Paused: "budget", Sessions: queue}
		return nil
	})
	llmInput.Store(50_000_000) // $7 measured since the start: far over the cap
	before := retained.Load()
	_, out, _ := run(t, "jobs", "tick")
	st, _ := state.Load(d.StateFile())
	if !strings.Contains(out, "backfill 1/1") || retained.Load() != before+1 || st.Backfill.Paused != "" {
		t.Errorf("retained %d, state %+v\n%s", retained.Load()-before, st.Backfill, out)
	}
}

// A backfill lock left by a dead process does not block every later run.
func TestBackfillTakesOverAStaleLock(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	d := pathsOf(home)
	_ = os.MkdirAll(d.LocksDir(), 0o700)
	_ = os.WriteFile(filepath.Join(d.LocksDir(), "job-backfill.lock"), []byte(`{"pid":999999,"command":"retain backfill","since":"2026-10-25T03:00:00Z"}`), 0o600)
	if code, out, errOut := run(t, "retain", "backfill", "--max-cost", "1"); code != output.OK || !strings.Contains(out, "finished") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// progressEvents is the JSON progress lines a --json run wrote on stderr.
func progressEvents(t *testing.T, errOut string) (evs []backfillEvent) {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(errOut), "\n") {
		var ev backfillEvent
		if l == "" || json.Unmarshal([]byte(l), &ev) != nil || ev.Event != "progress" {
			continue
		}
		evs = append(evs, ev)
	}
	return evs
}

// A long backfill says how far it is after each session, on stderr: stdout
// keeps its one envelope.
func TestBackfillReportsEachSession(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "newer", time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "older", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	code, out, errOut := run(t, "retain", "backfill", "--json")
	var env struct {
		Data backfillResult `json:"data"`
	}
	if code != output.OK || json.Unmarshal([]byte(out), &env) != nil || !env.Data.Finished {
		t.Fatalf("stdout must stay one envelope: exit %d\n%s", code, out)
	}
	var sessions []backfillEvent
	for _, ev := range progressEvents(t, errOut) {
		if ev.Step == "session" {
			sessions = append(sessions, ev)
		}
	}
	if len(sessions) != 2 || sessions[0].Session != "older" || sessions[0].Done != 1 || sessions[1].Session != "newer" || sessions[1].Done != 2 ||
		sessions[1].Total != 2 || sessions[1].Status != retain.Sent || sessions[0].Command != "retain backfill" || sessions[1].Currency != "USD" {
		t.Errorf("want one event per session, oldest first, counting up to 2/2: %+v\n%s", sessions, errOut)
	}

	oldSession(t, home, "third", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), false)
	code, out, errOut = run(t, "retain", "backfill")
	if code != output.OK || !strings.Contains(errOut, "1/1  sent  third") || strings.Contains(out, "1/1  sent") {
		t.Errorf("text progress belongs on stderr: exit %d\nstdout %s\nstderr %s", code, out, errOut)
	}
}

// A wait on the server's queue is said once, not left silent.
func TestBackfillSaysItWaitsForTheQueue(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "q1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	queued.Store(int64(backfillQueueLimit) + 5)
	_, _, errOut := run(t, "retain", "backfill", "--json")
	waits := 0
	for _, ev := range progressEvents(t, errOut) {
		if ev.Step == "queue" && ev.Status == "waiting" && strings.Contains(ev.Detail, "operations queued") {
			waits++
		}
	}
	if waits != 1 {
		t.Errorf("want one queue wait event, got %d\n%s", waits, errOut)
	}
}

// The tick runs unattended: its backfill writes no progress.
func TestJobsTickBackfillIsSilent(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	if code, _, _ := run(t, "retain", "backfill", "--queue"); code != output.OK {
		t.Fatalf("queue: exit %d", code)
	}
	code, out, errOut := run(t, "jobs", "tick")
	if code != output.OK || !strings.Contains(out, "backfill 1/1") || errOut != "" {
		t.Errorf("exit %d\nstdout %s\nstderr %q", code, out, errOut)
	}
}

func backfillStatusOf(t *testing.T) (int, backfillStatus) {
	t.Helper()
	code, out, errOut := run(t, "retain", "backfill", "--status", "--json")
	var env struct {
		Data backfillStatus `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("exit %d: %v\n%s%s", code, err, out, errOut)
	}
	return code, env.Data
}

// --status reads the progress from the machine alone, while a backfill
// runs and with the server down, and says what to do after a pause.
func TestBackfillStatus(t *testing.T) {
	home := devInstall(t, true) // pointed at a closed port: no server
	d := pathsOf(home)
	if code, s := backfillStatusOf(t); code != output.OK || s.Active || s.Finished || s.Total != 0 {
		t.Errorf("no backfill: exit %d %+v", code, s)
	}
	if _, out, _ := run(t, "retain", "backfill", "--status"); !strings.Contains(out, "no backfill") {
		t.Errorf("%s", out)
	}

	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: 5, Done: 2, MaxCost: 1.5, Currency: "USD", SpentCost: 0.25, SpentTokens: 1000,
			Sessions: []string{"/x/c.jsonl", "/x/d.jsonl", "/x/e.jsonl"}}
		return nil
	})
	if code, s := backfillStatusOf(t); code != output.OK || !s.Active || s.Running || s.Done != 2 || s.Total != 5 || s.Left != 3 ||
		s.Spent != 0.25 || s.MaxCost != 1.5 || s.Currency != "USD" || s.Finished {
		t.Errorf("queued: exit %d %+v", code, s)
	}
	l, err := state.TryAcquire(filepath.Join(d.LocksDir(), "job-backfill.lock"), "test")
	if err != nil {
		t.Fatal(err)
	}
	_, s := backfillStatusOf(t)
	_, out, _ := run(t, "retain", "backfill", "--status")
	_ = l.Release()
	if !s.Running || !strings.Contains(out, "2/5") || !strings.Contains(out, "sending now") {
		t.Errorf("a held lock is a running backfill: %+v\n%s", s, out)
	}
	if _, s := backfillStatusOf(t); s.Running {
		t.Errorf("released lock still running: %+v", s)
	}

	_ = state.Update(d, "test", func(s *state.State) error { s.Backfill.Paused = "budget"; return nil })
	if _, out, _ := run(t, "retain", "backfill", "--status"); !strings.Contains(out, "paused: budget") || !strings.Contains(out, "--max-cost") {
		t.Errorf("a budget pause must say how to resume: %s", out)
	}
	_ = state.Update(d, "test", func(s *state.State) error { s.Backfill.Paused = "interrupted"; return nil })
	if _, out, _ := run(t, "retain", "backfill", "--status"); !strings.Contains(out, "paused: interrupted") || !strings.Contains(out, "rerun backsight retain backfill") {
		t.Errorf("an interrupted backfill must say how to resume: %s", out)
	}

	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill.Sessions, s.Backfill.Done, s.Backfill.Paused = nil, 5, ""
		return nil
	})
	if _, s := backfillStatusOf(t); s.Active || !s.Finished || s.Done != 5 || s.Left != 0 {
		t.Errorf("finished: %+v", s)
	}
}

func TestBackfillStatusRefusesOtherFlags(t *testing.T) {
	devInstall(t, true)
	for _, extra := range [][]string{{"--plan"}, {"--max-cost", "2"}, {"--since", "2026-01-01"}, {"--allow-subscription"}} {
		if code, _, _ := run(t, append([]string{"retain", "backfill", "--status"}, extra...)...); code != output.Usage {
			t.Errorf("--status %v: exit %d, want %d", extra, code, output.Usage)
		}
	}
}

// spanRun is a backfill run that connect starts the sends over during:
// sids are queued (each with a save), and during the first request on
// matches the fake does what connect does: the backfill record becomes
// queue's (nil: dropped; else what setup queued after connect) and the
// sends generation goes up; cancel also interrupts the run (Ctrl-C).
type spanRun struct {
	sids   []string
	on     func(r *http.Request) bool
	queue  func(home string) *state.Backfill
	cancel bool
}

type spanned struct {
	home string
	st   state.State // state.json after the run
	err  error       // the run's
}

func onQueueRead(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/operations") }

func onSessionSend(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/v1/default/banks/claude-memory/memories"
}

func transcriptOf(home, sid string) string {
	return filepath.Join(home, ".claude", "projects", "-home-u-billing", sid+".jsonl")
}

// spanningConnect runs sr; the backfill record must be what connect left.
func spanningConnect(t *testing.T, sr spanRun) spanned {
	t.Helper()
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	d := pathsOf(home)
	var sessions []string
	for _, sid := range sr.sids {
		oldSession(t, home, sid, time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), true)
		sessions = append(sessions, transcriptOf(home, sid))
	}
	_ = state.Update(d, "test", func(s *state.State) error {
		s.Backfill = &state.Backfill{Total: len(sessions), MaxCost: 10, Currency: "USD", StartDay: "2026-10-24", Sessions: sessions}
		return nil
	})
	generation := sendsGeneration(d)
	cfg, sec, _ := loadServerConfig()
	f, err := newFlusher(d, home, cfg, sec, generation, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	var after state.State
	fakeHook = func(r *http.Request) {
		if sr.on(r) {
			once.Do(func() {
				var queue *state.Backfill
				if sr.queue != nil {
					queue = sr.queue(home)
				}
				_ = state.Update(d, "connect", func(s *state.State) error {
					s.Backfill = queue
					s.SendsGeneration++
					return nil
				})
				after, _ = state.Load(d.StateFile())
				if sr.cancel {
					cancel()
				}
			})
		}
	}
	_, err = runBackfill(ctx, f, d, cfg, retain.PricesFor(cfg.LLM.Model, 0, 0, 0, "USD"), false, nil)
	fakeHook = nil
	if after.SendsGeneration == 0 {
		t.Fatal("connect did not happen during the run")
	}
	st, _ := state.Load(d.StateFile())
	if !reflect.DeepEqual(st.Backfill, after.Backfill) {
		t.Errorf("backfill record %+v, connect left %+v", st.Backfill, after.Backfill)
	}
	var oe *output.Error
	if !errors.As(err, &oe) || oe.Code != output.Partial || !strings.HasPrefix(oe.Message, "backfill stopped: this PC's sends started over") {
		t.Errorf("runBackfill: %v", err)
	}
	return spanned{home: home, st: st, err: err}
}

// A backfill running across connect writes nothing for the old server:
// the backfill record connect dropped stays dropped, and nothing is sent.
func TestBackfillSpanningConnectRecordsNothing(t *testing.T) {
	r := spanningConnect(t, spanRun{sids: []string{"s1", "s2"}, on: onQueueRead})
	if r.st.Backfill != nil || retained.Load() != 0 {
		t.Errorf("backfill %+v, %d retained", r.st.Backfill, retained.Load())
	}
}

// newQueue is a backfill setup queued after connect.
func newQueue(home string) *state.Backfill {
	return &state.Backfill{Total: 1, MaxCost: 5, Currency: "USD", StartDay: "2026-10-28", Sessions: []string{transcriptOf(home, "s3")}}
}

// Interrupted after connect: the run does not pause the new backfill.
func TestBackfillSpanningConnectRecordsNoPause(t *testing.T) {
	r := spanningConnect(t, spanRun{sids: []string{"s1"}, on: onQueueRead, queue: newQueue, cancel: true})
	if b := r.st.Backfill; b == nil || b.Paused != "" || retained.Load() != 0 {
		t.Errorf("backfill %+v, %d retained", b, retained.Load())
	}
}

// Connect while the last extractions are measured: the measure is not
// recorded.
func TestBackfillSpanningConnectRecordsNoFinalMeasure(t *testing.T) {
	r := spanningConnect(t, spanRun{on: onQueueRead})
	if r.st.Backfill != nil {
		t.Errorf("backfill %+v", r.st.Backfill)
	}
}

// Connect right after a session went out: the session is not counted
// done, its saves stay queued for the new server, and its cursor (the new
// server's, were connect to have moved the old one) is not marked as
// having replayed them.
func TestBackfillSpanningConnectAfterASend(t *testing.T) {
	r := spanningConnect(t, spanRun{sids: []string{"s1", "s2"}, on: onSessionSend})
	if r.st.Backfill != nil || retained.Load() != 1 {
		t.Errorf("backfill %+v, %d retained (want s1's send only)", r.st.Backfill, retained.Load())
	}
	d := pathsOf(r.home)
	if cur, ok, _ := retain.LoadCursor(d.CursorsDir(), "s1"); !ok || cur.NotesReplayed {
		t.Errorf("s1's cursor: %+v (found %v)", cur, ok)
	}
	if n, _ := notesOutbox(d).Pending(); n != 1 {
		t.Errorf("want s1's save queued, got %d", n)
	}
}

// Connect while a session's save goes to the old server: the save stays
// queued for the new one, and the session's cursor is not marked as
// having replayed its saves.
func TestBackfillSpanningConnectDuringASave(t *testing.T) {
	onSave := func(r *http.Request) bool {
		if !onSessionSend(r) {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		return bytes.Contains(b, []byte(`"document_id":"note:`))
	}
	r := spanningConnect(t, spanRun{sids: []string{"s1"}, on: onSave})
	if retained.Load() != 2 {
		t.Errorf("%d retained, want s1 and its save", retained.Load())
	}
	d := pathsOf(r.home)
	if cur, ok, _ := retain.LoadCursor(d.CursorsDir(), "s1"); !ok || cur.NotesReplayed {
		t.Errorf("s1's cursor: %+v (found %v)", cur, ok)
	}
	if n, _ := notesOutbox(d).Pending(); n != 1 {
		t.Errorf("want s1's save queued, got %d", n)
	}
}

// The same, with a new backfill queued after connect: the old run neither
// pauses it nor counts its sessions done, and a run begun after connect
// sends it.
func TestBackfillSpanningConnectLeavesTheNewQueue(t *testing.T) {
	r := spanningConnect(t, spanRun{sids: []string{"s1", "s2"}, on: onQueueRead, queue: func(home string) *state.Backfill {
		oldSession(t, home, "s3", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
		return newQueue(home)
	}})
	if b := r.st.Backfill; b == nil || b.Paused != "" || b.Done != 0 || len(b.Sessions) != 1 || retained.Load() != 0 {
		t.Fatalf("the new backfill: %+v, %d retained", b, retained.Load())
	}
	d := pathsOf(r.home)
	generation := sendsGeneration(d)
	cfg, sec, _ := loadServerConfig()
	f, err := newFlusher(d, r.home, cfg, sec, generation, false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := runBackfill(context.Background(), f, d, cfg, retain.PricesFor(cfg.LLM.Model, 0, 0, 0, "USD"), false, nil)
	st, _ := state.Load(d.StateFile())
	if err != nil || !res.Finished || st.Backfill == nil || st.Backfill.Done != 1 || len(st.Backfill.Sessions) != 0 || retained.Load() != 1 {
		t.Errorf("a run after connect: %+v %v, state %+v, %d retained", res, err, st.Backfill, retained.Load())
	}
}

// saveLine is memory_store's call id, in session s1 run in billing, and its
// answer, as Claude Code writes them.
func saveLine(home, id, project, text, answer string, refused bool) string {
	at := `"sessionId":"s1","cwd":"` + testtool.JSONPath(filepath.Join(home, "billing")) + `","timestamp":"2026-09-20T09:00:00Z"`
	return `{"type":"assistant","uuid":"a-` + id + `",` + at + `,"message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"mcp__plugin_backsight_memory__memory_store","input":{"kind":"lesson","project":"` + project + `","text":"` + text + `"}}]}}` + "\n" +
		`{"type":"user","uuid":"r-` + id + `",` + at + `,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":"` + answer + `","is_error":` + strconv.FormatBool(refused) + `}]}}` + "\n"
}

// A note memory_store refused never leaves through the past sessions: the
// plan does not count it and neither backfill nor the tick that continues
// a queued one sends it. A note whose project was kept out since is left
// too; one queued while the server was down, or whose call was cut, goes out.
func TestBackfillSendsNoRefusedNote(t *testing.T) {
	for name, send := range map[string]func(t *testing.T){
		"retain backfill": func(t *testing.T) { run(t, "retain", "backfill") },
		"jobs tick": func(t *testing.T) {
			run(t, "retain", "backfill", "--queue")
			run(t, "jobs", "tick")
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			fastBackfill(t)
			oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
			recordLaunch(t, home, "o1", "secret", putDir(t, filepath.Join(home, "src", "secret"), "retain = false\n"))
			p := filepath.Join(home, ".claude", "projects", "-home-u-billing", "s1.jsonl")
			fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = fh.WriteString(saveLine(home, "t1", "gone", "REFUSED-THEN", "project gone is excluded from memory (privacy.exclude_paths contains /src/gone): nothing stored", true) +
				saveLine(home, "t2", "secret", "KEPT-OUT-SINCE", "stored (lesson, project secret) note:x", false) +
				saveLine(home, "t3", "shop", "QUEUED-THEN", "queued (lesson, project shop) note:y", false) +
				saveLine(home, "t4", "shop", "CUT-THEN", "MCP error -32000: Connection closed", true))
			_ = fh.Close()
			_, out, _ := run(t, "retain", "backfill", "--plan", "--json")
			var env struct {
				Data backfillResult `json:"data"`
			}
			_ = json.Unmarshal([]byte(out), &env)
			if env.Data.Plan.Notes != 2 {
				t.Errorf("the plan counts %d notes, want 2\n%s", env.Data.Plan.Notes, out)
			}
			send(t)
			var notes []string
			for i, tags := range retainedTags {
				if strings.Contains(tags, "source:note") {
					notes = append(notes, retainedContents[i])
				}
			}
			if len(notes) != 2 || !strings.Contains(strings.Join(notes, " "), "QUEUED-THEN") || !strings.Contains(strings.Join(notes, " "), "CUT-THEN") {
				t.Errorf("notes sent: %q", notes)
			}
		})
	}
}

func TestPriceBackfillMistralSmall4MaxCost(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	writeMistralLLM(t, home)
	fastBackfill(t)
	oldSession(t, home, "a", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
	oldSession(t, home, "b", time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC), false)
	llmPerRetain.Store(10_000_000)
	t.Cleanup(func() { llmPerRetain.Store(0) })
	before := retained.Load()
	code, out, errOut := run(t, "retain", "backfill", "--max-cost", "1")
	if code != output.Partial || !strings.Contains(out+errOut, "paused: budget") || retained.Load() != before+1 {
		t.Fatalf("exit %d, retained %d\n%s%s", code, retained.Load()-before, out, errOut)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	// The first 10M input tokens cost 1.50 USD at Small 4's 0.15 input
	// price, so the 1.00 USD cap pauses with the second session queued.
	if st.Backfill == nil || st.Backfill.Paused != "budget" || len(st.Backfill.Sessions) != 1 ||
		st.Backfill.SpentCost < 1.49 || st.Backfill.SpentCost > 1.51 || st.Backfill.MaxCost != 1 || st.Backfill.Currency != "USD" {
		t.Errorf("state %+v", st.Backfill)
	}
}
