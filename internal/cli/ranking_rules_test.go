package cli

import (
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/session"
)

// stateOnlyRecall answers a state-only memory (best score), a memory
// mixing state with a lesson, and a decision; every source fact listed.
func stateOnlyRecall() {
	recallAnswer = `[{"id":"5a5a5a5a-0000-4000-8000-000000000001","text":"PR 412 merged as commit abc123.","type":"observation","tags":["project:billing"],"source_fact_ids":["f1"],"scores":{"reranker":0.95}},
		{"id":"6b6b6b6b-0000-4000-8000-000000000002","text":"The pin moved because 1.2.0 kept stale text.","type":"observation","tags":["project:billing"],"source_fact_ids":["f2","f3"],"scores":{"reranker":0.9}},
		{"id":"7c7c7c7c-0000-4000-8000-000000000003","text":"Billing keeps PostgreSQL 16.","type":"observation","tags":["project:billing"],"source_fact_ids":["f4"],"scores":{"reranker":0.85}}]`
	recallSourceFacts = `{"f1":{"tags":["kind:state","source:chat"]},"f2":{"tags":["kind:state","source:chat"]},"f3":{"tags":["kind:lesson","source:chat"]},"f4":{"tags":["kind:decision","source:note"]}}`
}

const stateOnlyText = "PR 412 merged as commit abc123."

// skipStates turns the rule on: off by default, the replay on real
// prompts having graded the left-out states useful.
const skipStates = "[recall]\nprompt_skip_kinds = [\"state\"]"

// With the rule on, a state-only memory never reaches a prompt, its place
// going to the next memory; a memory mixing state with another kind is
// kept. The prompt event and the shows line count it.
func TestPromptRecallSkipsStateOnlyMemories(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, skipStates)
	stateOnlyRecall()
	c := prompt(t, home, "s1", longPrompt).Specific.Context
	if strings.Contains(c, stateOnlyText) || !strings.Contains(c, "kept stale text") || !strings.Contains(c, "PostgreSQL 16") {
		t.Fatalf("context:\n%s", c)
	}
	if ev := lastPrompt(t, home); ev["skipped"] != 1.0 {
		t.Errorf("prompt event skipped %v, want 1: %v", ev["skipped"], ev)
	}
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || shows[0].Skipped != 1 {
		t.Fatalf("shows %+v", shows)
	}
	for _, it := range shows[0].Items {
		if strings.HasPrefix(it.ID, "5a5a5a5a") {
			t.Errorf("the skipped memory is journalled as shown: %+v", it)
		}
	}
}

// By default (recall.prompt_skip_kinds = []) the state-only memory
// reaches the prompt, and nothing is counted.
func TestPromptKeepsStateOnlyMemoriesByDefault(t *testing.T) {
	home := hookHome(t)
	stateOnlyRecall()
	if c := prompt(t, home, "s1", longPrompt).Specific.Context; !strings.Contains(c, stateOnlyText) {
		t.Fatalf("context:\n%s", c)
	}
	if ev := lastPrompt(t, home); ev["skipped"] != nil {
		t.Errorf("skipped %v with the rule off", ev["skipped"])
	}
}

// The gate's answer leaves the state-only memory out too.
func TestGateSkipsStateOnlyMemories(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, skipStates)
	stateOnlyRecall()
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts = 2; return nil })
	g := gate(t, home)
	if g.Specific.Decision != "deny" || strings.Contains(g.Specific.Reason, stateOnlyText) || !strings.Contains(g.Specific.Reason, "kept stale text") {
		t.Fatalf("%+v", g)
	}
}

// So does the recall on a failed tool call.
func TestFailureRecallSkipsStateOnlyMemories(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, skipStates+"\nfailure_pitfalls = true")
	stateOnlyRecall()
	c := failure(t, home, "s1", "Bash", npmError, nil).Specific.Context
	if strings.Contains(c, stateOnlyText) || !strings.Contains(c, "kept stale text") {
		t.Fatalf("context:\n%s", c)
	}
}

// Searches keep it: memory_search and backsight search.
func TestSearchesKeepStateOnlyMemories(t *testing.T) {
	cs := mcpSession(t)
	stateOnlyRecall()
	if out, isErr := call(t, cs, "memory_search", map[string]any{"queries": []string{"pin"}}); isErr || !strings.Contains(out, stateOnlyText) {
		t.Errorf("memory_search: %v\n%s", isErr, out)
	}
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	stateOnlyRecall()
	t.Setenv("BACKSIGHT_PROJECT", "billing")
	if _, out, _ := run(t, "search", "pin"); !strings.Contains(out, stateOnlyText) {
		t.Errorf("backsight search:\n%s", out)
	}
}

// Two memories within recall.date_tiebreak reach the prompt newer first,
// and the prompt event counts the hits moved; with the key at 0 the
// reranker's order stands.
func TestPromptRecallBreaksNearTiesByDate(t *testing.T) {
	answer := `[{"id":"1a1a1a1a-0000-4000-8000-000000000001","text":"backsight pins Hindsight 1.1.0.","type":"observation","tags":["project:billing"],"occurred_start":"2026-10-10T10:00:00Z","source_fact_ids":["f1"],"scores":{"reranker":0.995}},
		{"id":"2b2b2b2b-0000-4000-8000-000000000002","text":"backsight pins Hindsight 1.3.1.","type":"observation","tags":["project:billing"],"occurred_start":"2026-12-01T10:00:00Z","source_fact_ids":["f2"],"scores":{"reranker":0.99}}]`
	facts := `{"f1":{"tags":["kind:decision"]},"f2":{"tags":["kind:decision"]}}`
	for _, c := range []struct {
		config, first string
		moved         any
	}{
		{"", "1.3.1", 2.0},
		{"[recall]\ndate_tiebreak = 0", "1.1.0", nil},
	} {
		home := hookHome(t)
		if c.config != "" {
			appendConfig(t, home, c.config)
		}
		recallAnswer, recallSourceFacts = answer, facts
		ctx := prompt(t, home, "s1", longPrompt).Specific.Context
		i, j := strings.Index(ctx, "1.3.1"), strings.Index(ctx, "1.1.0")
		if i < 0 || j < 0 || (c.first == "1.3.1") != (i < j) {
			t.Errorf("%q: want %s first in:\n%s", c.config, c.first, ctx)
		}
		if ev := lastPrompt(t, home); ev["moved"] != c.moved {
			t.Errorf("%q: moved %v, want %v", c.config, ev["moved"], c.moved)
		}
	}
}
