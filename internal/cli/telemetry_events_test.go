package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
)

// eventsNamed is every telemetry line of the event name, in order.
func eventsNamed(t *testing.T, home, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(telemetryText(t, home), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(l), &e) == nil && e["event"] == name {
			out = append(out, e)
		}
	}
	return out
}

// lastPrompt is the newest prompt event of the session.
func lastPrompt(t *testing.T, home string) map[string]any {
	t.Helper()
	evs := eventsNamed(t, home, "prompt")
	if len(evs) == 0 {
		t.Fatal("no prompt event")
	}
	return evs[len(evs)-1]
}

func TestPromptEmptyReasons(t *testing.T) {
	cases := map[string]struct {
		answer string
		extra  string
		seen   []string
		status int64 // the recall endpoint's failure status, when it fails
		// failTag: only the scope asking for this tag fails; the other answers.
		failTag string
		want    string
	}{
		"no_candidates": {answer: "[]", want: "no_candidates"},
		"below_floor":   {answer: hits(0.1), want: "below_floor"},
		"all_seen":      {answer: hits(0.9), seen: []string{"m1"}, want: "all_seen"},
		"capped":        {answer: hits(0.9), extra: "[recall]\nprompt_chars = 20", want: "capped"},
		"error":         {answer: "[]", status: 500, want: "error"},
		// One scope down is not an outage: the other's answer speaks.
		"one scope down, none found":  {answer: "[]", failTag: "project:billing", want: "no_candidates"},
		"one scope down, below_floor": {answer: hits(0.1), failTag: "project:billing", want: "below_floor"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			if c.extra != "" {
				appendConfig(t, home, c.extra)
			}
			if c.seen != nil {
				_ = sessions(home).Update("s1", func(st *session.State) error { st.Seen = c.seen; return nil })
			}
			recallAnswer = c.answer
			recallFailTag = c.failTag
			if c.status != 0 {
				recallStatus.Store(c.status)
				t.Cleanup(func() { recallStatus.Store(0) })
			}
			prompt(t, home, "s1", longPrompt)
			ev := lastPrompt(t, home)
			if ev["decision"] != "recall" || ev["injected"] != float64(0) || ev["empty"] != c.want {
				t.Errorf("event %v, want empty %q", ev, c.want)
			}
		})
	}

	t.Run("an injection and a skip carry no empty key", func(t *testing.T) {
		home := hookHome(t)
		recallAnswer = hits(0.9)
		prompt(t, home, "s1", longPrompt)
		ev := lastPrompt(t, home)
		if ev["injected"] != float64(1) {
			t.Fatalf("event %v", ev)
		}
		if _, has := ev["empty"]; has {
			t.Errorf("an injecting prompt has empty: %v", ev)
		}
		prompt(t, home, "s1", "ok") // too short: skip
		ev = lastPrompt(t, home)
		if ev["decision"] != "skip" {
			t.Fatalf("event %v", ev)
		}
		if _, has := ev["empty"]; has {
			t.Errorf("a skipped prompt has empty: %v", ev)
		}
	})
}

// The prompt event says what the limits left out (issue 328): memories
// cut by the count, by the size, and shown as a shortened headline.
func TestPromptEventSaysWhatTheLimitsLeftOut(t *testing.T) {
	t.Run("by the count", func(t *testing.T) {
		home := hookHome(t)
		recallAnswer = hits(0.6, 0.6, 0.6, 0.6, 0.6)
		prompt(t, home, "s1", longPrompt)
		ev := lastPrompt(t, home)
		if ev["injected"] != float64(3) || ev["cut_count"] != float64(2) {
			t.Fatalf("event %v", ev)
		}
		if _, has := ev["cut_size"]; has {
			t.Errorf("nothing was cut by size: %v", ev)
		}
	})
	t.Run("by the size", func(t *testing.T) {
		home := hookHome(t)
		appendConfig(t, home, "[recall]\nprompt_chars = 100") // one dated line, not two
		recallAnswer = hits(0.9, 0.9, 0.9, 0.9)
		prompt(t, home, "s1", longPrompt)
		ev := lastPrompt(t, home)
		if ev["injected"] != float64(1) || ev["cut_size"] != float64(3) {
			t.Fatalf("event %v", ev)
		}
		if _, has := ev["cut_count"]; has {
			t.Errorf("nothing was cut by the count: %v", ev)
		}
	})
	t.Run("shortened", func(t *testing.T) {
		home := hookHome(t)
		recallAnswer = `[{"id":"m1","text":"` + strings.Repeat("billing keeps PostgreSQL 16 ", 80) + `","type":"observation","tags":["project:billing"],"scores":{"reranker":0.9}},
			{"id":"m2","text":"Billing deploys are frozen on Fridays.","type":"observation","tags":["project:billing"],"scores":{"reranker":0.8}}]`
		prompt(t, home, "s1", longPrompt)
		ev := lastPrompt(t, home)
		if ev["injected"] != float64(2) || ev["shortened"] != float64(1) {
			t.Fatalf("event %v", ev)
		}
	})
}

// A prompt's memories stay within what the session budget has left, like
// the failure recall's (review of issue 328).
func TestPromptRecallKeepsToTheSessionBudget(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9, 0.9, 0.9)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.CharsInjected = 5900; return nil }) // one dated line, not two
	h := prompt(t, home, "s1", longPrompt)
	block, _, _ := strings.Cut(h.Specific.Context, "\n"+instructions.CreditAsk)
	lines := strings.TrimPrefix(block, instructions.RecallHeader+"\n")
	if n := len([]rune(lines)); n == 0 || n > 100 {
		t.Fatalf("memory lines take %d chars with 100 left in the session budget:\n%s", n, h.Specific.Context)
	}
	if ev := lastPrompt(t, home); ev["injected"] != float64(1) || ev["cut_size"] != float64(2) {
		t.Errorf("event %v", ev)
	}
}

func TestStoreEvents(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	if code, _, _ := run(t, "store", "--kind", "decision", "--project", "billing", "x"); code != output.OK {
		t.Fatalf("exit %d", code)
	}
	if code, _, _ := run(t, "store", "--kind", "nope", "--project", "billing", "x"); code != output.Usage {
		t.Fatalf("a bad kind exits %d, want %d", code, output.Usage)
	}
	evs := eventsNamed(t, home, "store")
	if len(evs) != 2 || evs[0]["result"] != "saved" || evs[0]["kind"] != "decision" || evs[1]["result"] != "refused" || evs[1]["kind"] != "" || evs[1]["reason"] != "kind" {
		t.Fatalf("store events %v", evs)
	}

	cs := mcpConnect(t, home)
	recallAnswer = "[]"
	if _, isErr := call(t, cs, "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff."}); isErr {
		t.Fatal("memory_store failed")
	}
	if _, isErr := call(t, cs, "memory_store", map[string]any{"kind": "idea", "text": "A fine idea."}); !isErr {
		t.Fatal("an unknown kind was stored")
	}
	evs = eventsNamed(t, home, "store")
	if len(evs) != 4 || evs[2]["result"] != "saved" || evs[2]["kind"] != "lesson" || evs[3]["result"] != "refused" || evs[3]["kind"] != "" || evs[3]["reason"] != "kind" {
		t.Fatalf("memory_store events %v", evs)
	}
}

func TestCorrectionThatReplacesIsAnUpdatedStore(t *testing.T) {
	cs, home := creditSession(t)
	showIn(t, home, "S", creditA)
	rawFact(creditA)
	out, isErr := call(t, cs, "memory_credit", verdict("wrong", "aaaaaaaa"))
	if isErr || !retiredRE.MatchString(out) {
		t.Fatalf("%v %s", isErr, out)
	}
	evs := eventsNamed(t, home, "store")
	if len(evs) != 1 || evs[0]["result"] != "updated" || evs[0]["kind"] != "correction" {
		t.Errorf("store events %v", evs)
	}
}

// breakFeedbackDir puts a file where the feedback directory goes: every
// write under it fails.
func breakFeedbackDir(t *testing.T, home string) {
	t.Helper()
	dir := pathsOf(home).FeedbackDir()
	_ = os.RemoveAll(dir)
	_ = os.MkdirAll(filepath.Dir(dir), 0o700)
	if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reasonsOf is the reasons of the feedback_error lines; it fails when a
// line carries an error text or anything but a reason.
func reasonsOf(t *testing.T, home string) []string {
	t.Helper()
	var reasons []string
	for _, e := range eventsNamed(t, home, "feedback_error") {
		if _, has := e["error"]; has {
			t.Errorf("a feedback_error carries an error text: %v", e)
		}
		r, _ := e["reason"].(string)
		reasons = append(reasons, r)
	}
	return reasons
}

func TestFeedbackErrorsCarryAReasonOnly(t *testing.T) {
	t.Run("hook: turn pointer and journal", func(t *testing.T) {
		home := hookHome(t)
		breakFeedbackDir(t, home)
		recallAnswer = hits(0.9)
		prompt(t, home, "s1", longPrompt)
		got := reasonsOf(t, home)
		if !slices.Contains(got, telemetry.FeedbackReasonTurnPointer) || !slices.Contains(got, telemetry.FeedbackReasonJournalWrite) {
			t.Errorf("reasons %v", got)
		}
	})
	t.Run("mcp search journal", func(t *testing.T) {
		cs, home := creditSession(t)
		breakFeedbackDir(t, home)
		recallAnswer = hits(0.9)
		call(t, cs, "memory_search", map[string]any{"queries": []string{"billing database"}})
		// The ledger under a regular file: on POSIX a path there is
		// ENOTDIR, so neither ledger.db nor ledger.json can be read. On
		// Windows it is not found (the repo's note on this:
		// internal/server/native_guard_test.go:496), so ledger.db is
		// missing and the missing ledger.json reads as an empty ledger.
		want := []string{telemetry.FeedbackReasonLedgerUnreadable, telemetry.FeedbackReasonLedgerJSON, telemetry.FeedbackReasonJournalWrite}
		if runtime.GOOS == "windows" {
			want = []string{telemetry.FeedbackReasonLedgerMissing, telemetry.FeedbackReasonJournalWrite}
		}
		if got := reasonsOf(t, home); !slices.Equal(got, want) {
			t.Errorf("reasons %v", got)
		}
	})
	t.Run("mcp verdict journal", func(t *testing.T) {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("read-only permissions do not stop root or Windows from appending")
		}
		cs, home := creditSession(t)
		showIn(t, home, "S", creditA)
		rawFact(creditA)
		dir := pathsOf(home).FeedbackDir()
		// the journal stays readable for the shows check, but cannot be appended to
		entries, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
		for _, f := range entries {
			_ = os.Chmod(f, 0o400)
		}
		_ = os.Chmod(dir, 0o500)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		call(t, cs, "memory_credit", verdict("wrong", "aaaaaaaa"))
		if got := reasonsOf(t, home); len(got) == 0 || slices.ContainsFunc(got, func(r string) bool { return r != telemetry.FeedbackReasonJournalWrite }) {
			t.Errorf("reasons %v", got)
		}
	})
	t.Run("settle", func(t *testing.T) {
		home := devInstall(t, true)
		pointAt(t, home, fakeHindsight(t))
		breakFeedbackDir(t, home)
		run(t, "jobs", "tick")
		if got := reasonsOf(t, home); !slices.Contains(got, telemetry.FeedbackReasonLedgerFold) {
			t.Errorf("reasons %v", got)
		}
	})
	t.Run("shared combine", func(t *testing.T) {
		home := devInstall(t, true)
		pointAt(t, home, fakeHindsight(t))
		dir := pathsOf(home).FeedbackDir()
		_ = os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(feedback.SharedCacheFile(dir), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, "jobs", "tick")
		if got := reasonsOf(t, home); !slices.Equal(got, []string{telemetry.FeedbackReasonSharedCombine}) {
			t.Errorf("reasons %v", got)
		}
	})
}

// A note the server quarantined is a refused store, not a saved one; a
// refusal names its reason, other for an error that names none.
func TestStoreEventOfAQuarantinedNoteIsRefused(t *testing.T) {
	got := storeEvent("decision", storeResult{Status: "rejected", Document: "note:x"}, false, errors.New("quarantined"))
	if got.Result != "refused" || got.Kind != "decision" || got.Reason != telemetry.StoreReasonServer {
		t.Errorf("%+v", got)
	}
	if got := storeEvent("decision", storeResult{Status: "stored", Document: "note:x"}, false, nil); got.Result != "saved" || got.Reason != "" {
		t.Errorf("%+v", got)
	}
	if got := storeEvent("decision", storeResult{}, false, errors.New("boom")); got.Result != "refused" || got.Reason != telemetry.StoreReasonOther {
		t.Errorf("%+v", got)
	}
	wrapped := fmt.Errorf("x: %w", refuse(telemetry.StoreReasonPaused, errors.New("paused")))
	if got := storeEvent("decision", storeResult{}, false, wrapped); got.Reason != telemetry.StoreReasonPaused {
		t.Errorf("%+v", got)
	}
}
