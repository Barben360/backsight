package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/session"
)

// vibeFire runs one event handler in-process as Vibe (the supervisor has
// its own tests) and returns the raw answer.
func vibeFire(t *testing.T, event string, in map[string]any) []byte {
	t.Helper()
	raw, _ := json.Marshal(in)
	out, err := handleHook(harness.WithAdapter(context.Background(), harness.Vibe{}), event, raw)
	if err != nil {
		t.Fatalf("%s: %v", event, err)
	}
	return out
}

// vibeAnswer parses a Vibe answer's shapes.
func vibeAnswer(t *testing.T, raw []byte) (context_ string, decision, reason string) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("invalid JSON: %s", raw)
	}
	if hso, ok := m["hook_specific_output"].(map[string]any); ok {
		context_, _ = hso["additional_context"].(string)
	}
	decision, _ = m["decision"].(string)
	reason, _ = m["reason"].(string)
	return context_, decision, reason
}

// A child's pre_agent (parent_session_id set) gets no prompt recall
// (0104's hook-input row): the payload the b4-sub run recorded, fired at
// the prompt handler, is skipped — no prompt counted, no answer — while
// the same prompt on the main session is counted.
func TestVibeChildPromptGetsNoRecall(t *testing.T) {
	home := hookHome(t)
	child := map[string]any{
		"session_id":        "child-64fc103b3a23033621ccd38e",
		"parent_session_id": "1da1eefb-ae6d-8504-aa5b-51a30828f0b7",
		"transcript_path":   filepath.Join(home, "logs", "session", "unified", "child-64fc103b3a23033621ccd38e"),
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "explore",
		"turn_id":           "child-64fc103b3a23033621ccd38e:turn:1",
		"input_kind":        "user",
		"prompt":            "Say hello and stop.",
	}
	if out := vibeFire(t, harness.EventUserPromptSubmit, child); out != nil {
		t.Errorf("a child's prompt got an answer: %s", out)
	}
	st, _ := sessions(home).Load("child-64fc103b3a23033621ccd38e")
	if st.Prompts != 0 {
		t.Errorf("a child's prompt was counted: %d", st.Prompts)
	}
	// The control: the same prompt on the main session is a prompt.
	main := map[string]any{
		"session_id":        "1da1eefb-ae6d-8504-aa5b-51a30828f0b7",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "default",
		"turn_id":           "turn-962cd2bed43328b2f54380e4c43b50ff",
		"input_kind":        "user",
		"prompt":            "Say hello and stop.",
	}
	vibeFire(t, harness.EventUserPromptSubmit, main)
	st, _ = sessions(home).Load("1da1eefb-ae6d-8504-aa5b-51a30828f0b7")
	if st.Prompts != 1 {
		t.Errorf("the main prompt was not counted: %d", st.Prompts)
	}
}

// A Vibe turn that starts on queued context (input_kind context) is
// machine-written: no recall answers it (0104 D3's machine-prompt guard).
func TestVibeContextTurnIsMachine(t *testing.T) {
	home := hookHome(t)
	payload := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "default",
		"turn_id":           "turn-1",
		"input_kind":        "context",
		"prompt":            "",
		"context":           "Runtime notification:\n{\"id\":\"subagent:child-1:explore:1:completed\"}",
	}
	if out := vibeFire(t, harness.EventUserPromptSubmit, payload); out != nil {
		t.Errorf("a context turn got an answer: %s", out)
	}
	st, _ := sessions(home).Load("s1")
	if st.Prompts != 0 {
		t.Errorf("a context turn was counted as a prompt: %d", st.Prompts)
	}
}

// The subagent-start row's parent guard and dedupe (0104 D3): the *
// matcher fires on the main session's turns too, and those get nothing;
// a child's first pre_agent gets the short guide, its later ones nothing.
func TestVibeSubagentStartGuardAndDedupe(t *testing.T) {
	home := hookHome(t)
	main := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "default",
		"turn_id":           "turn-1",
		"input_kind":        "user",
		"prompt":            "hello",
	}
	if out := vibeFire(t, harness.EventSubagentStart, main); out != nil {
		t.Errorf("a main turn got the subagent guide: %s", out)
	}
	child := map[string]any{
		"session_id":        "child-64fc103b3a23033621ccd38e",
		"parent_session_id": "s1",
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "explore",
		"turn_id":           "child-64fc103b3a23033621ccd38e:turn:1",
		"input_kind":        "user",
		"prompt":            "Say hello and stop.",
	}
	out := vibeFire(t, harness.EventSubagentStart, child)
	ctx, _, _ := vibeAnswer(t, out)
	if !strings.HasPrefix(ctx, instructions.SubagentGuide) {
		t.Errorf("the child's first turn got no guide: %q", ctx)
	}
	st, _ := sessions(home).Load("child-64fc103b3a23033621ccd38e")
	if !st.SubagentGuided {
		t.Error("the guide mark was not recorded in the child's state")
	}
	// The row fires on every child pre_agent; only the first answers.
	child["turn_id"] = "child-64fc103b3a23033621ccd38e:turn:2"
	if out := vibeFire(t, harness.EventSubagentStart, child); out != nil {
		t.Errorf("the child's second turn got the guide again: %s", out)
	}
}

// The question gate fires on Vibe's qualified question tool and denies
// once per prompt when no memory tool ran (SPEC §6.2), in Vibe's deny
// shape; a memory tool call is not a question.
func TestVibeQuestionGate(t *testing.T) {
	home := hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts = 2; return nil })
	payload := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_tool",
		"tool_name":         "ui.ask_user_question",
		"tool_call_id":      "typescript:3:call_fake_ts:0:tool:0",
		"tool_input":        map[string]any{"questions": []any{map[string]any{"question": "Which?"}}},
	}
	out := vibeFire(t, harness.EventPreToolUse, payload)
	_, decision, reason := vibeAnswer(t, out)
	if decision != "deny" || reason != instructions.GateReason {
		t.Errorf("gate answer: decision %q reason %q", decision, reason)
	}
	// Denied once: the same call again is let through.
	if out := vibeFire(t, harness.EventPreToolUse, payload); out != nil {
		t.Errorf("the gate denied twice: %s", out)
	}
	// A memory tool call is not a question: it is not gated, and block 5's
	// injector answers it with the session id in the call's arguments
	// (0104 D4), the call's own arguments preserved.
	payload["tool_name"] = "mcp_backsight.memory_search"
	out = vibeFire(t, harness.EventPreToolUse, payload)
	_, decision, _ = vibeAnswer(t, out)
	if decision != "" {
		t.Errorf("a memory call was gated: %s", out)
	}
	var answer struct {
		HookSpecificOutput struct {
			ToolInput map[string]any `json:"tool_input"`
		} `json:"hook_specific_output"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatalf("the injector's answer: %v (%s)", err, out)
	}
	if got := answer.HookSpecificOutput.ToolInput["_backsight_session"]; got != "s1" {
		t.Errorf("a memory call got no injected session: %s", out)
	}
	if _, ok := answer.HookSpecificOutput.ToolInput["questions"]; !ok {
		t.Errorf("the injector dropped the call's own arguments: %s", out)
	}
}

// The post-tool-use handler reads Vibe's qualified memory tool names and
// the result's text rendering (tool_output_text, tool_output being null
// on an MCP call): a search's shows are journaled under the session.
func TestVibePostToolUseJournalsShows(t *testing.T) {
	home := hookHome(t)
	const id = "0b4c2a52-1111-2222-3333-444455556666"
	payload := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "post_tool",
		"tool_name":         "mcp_backsight.memory_search",
		"tool_call_id":      "typescript:3:call_fake_ts:0:tool:0",
		"tool_input":        map[string]any{"queries": []any{"billing"}},
		"tool_status":       "success",
		"tool_output":       nil,
		"tool_output_text":  "1. Billing keeps PostgreSQL 16 (" + id + ")",
		"tool_error":        nil,
		"duration_ms":       5,
	}
	if out := vibeFire(t, harness.EventPostToolUse, payload); out != nil {
		t.Errorf("post-tool-use answered: %s", out)
	}
	st, _ := sessions(home).Load("s1")
	if !slices.Contains(st.Seen, id) {
		t.Errorf("the show was not journaled: seen %v", st.Seen)
	}
	if !st.TurnSearched {
		t.Error("the search flag was not set")
	}
}

// Vibe fires both post_tool rows on every matching call (its hooks.toml
// cannot filter on tool_status), so the handler filters on the payload:
// a failed call journals nothing and sets no searched flag — the gate
// must not let a question through on a search that never returned. The
// recorded failure payload (hooks/post_tool.failure.json) is the
// fixture; the same call with status success is the control.
func TestVibePostToolUseSkipsAFailedCall(t *testing.T) {
	home := hookHome(t)
	const id = "0b4c2a52-1111-2222-3333-444455556666"
	payload := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "post_tool",
		"tool_name":         "mcp_backsight.memory_search",
		"tool_call_id":      "typescript:3:call_fake_ts:0:tool:0",
		"tool_input":        map[string]any{"queries": []any{"billing"}},
		"tool_status":       "failure",
		"tool_output":       nil,
		"tool_output_text":  "The provided tool call failed",
		"tool_error":        "The provided tool call failed",
		"duration_ms":       376,
	}
	if out := vibeFire(t, harness.EventPostToolUse, payload); out != nil {
		t.Errorf("post-tool-use answered: %s", out)
	}
	st, _ := sessions(home).Load("s1")
	if st.TurnSearched {
		t.Error("a failed call set the gate's searched flag")
	}
	if len(st.Seen) != 0 || len(st.Stored) != 0 {
		t.Errorf("a failed call journaled: seen %v stored %v", st.Seen, st.Stored)
	}
	// The control: the same call with status success journals.
	payload["tool_status"] = "success"
	payload["tool_output_text"] = "1. Billing keeps PostgreSQL 16 (" + id + ")"
	payload["tool_error"] = nil
	if out := vibeFire(t, harness.EventPostToolUse, payload); out != nil {
		t.Errorf("post-tool-use answered: %s", out)
	}
	st, _ = sessions(home).Load("s1")
	if !st.TurnSearched || !slices.Contains(st.Seen, id) {
		t.Errorf("the success control did not journal: searched %v seen %v", st.TurnSearched, st.Seen)
	}
}

// The failure row fires on successes too on Vibe (same schema limit), so
// its handler filters on the payload as well. Every other field here says
// failure (a long error text) and only tool_status says success: the
// status field alone must stop the handler — no pitfall search, not even
// the handler's telemetry. Fired with a non-backsight tool so the
// own_tool skip cannot mask the guard; the same payload with status
// failure is the control.
func TestVibeFailureHandlerSkipsANonFailureCall(t *testing.T) {
	home := hookHome(t)
	failureOn(t, home)
	recallAnswer = hits(0.95)
	recallQueries = nil
	payload := map[string]any{
		"session_id":       "s1",
		"cwd":              filepath.Join(home, "billing"),
		"hook_event_name":  "post_tool",
		"tool_name":        "Bash",
		"tool_call_id":     "typescript:3:call_fake_ts:0:tool:0",
		"tool_input":       map[string]any{"command": "npm test"},
		"tool_status":      "success",
		"tool_output_text": npmError,
		"tool_error":       npmError,
	}
	if out := vibeFire(t, harness.EventPostToolUseFailure, payload); out != nil {
		t.Errorf("the failure handler answered a success: %s", out)
	}
	if len(recallQueries) != 0 {
		t.Errorf("a success payload reached the pitfall search: %v", recallQueries)
	}
	if tel := telemetryText(t, home); strings.Contains(tel, "failure_recall") {
		t.Errorf("the failure handler ran on a success payload:\n%s", tel)
	}
	// The control: the same call with status failure searches.
	payload["tool_status"] = "failure"
	vibeFire(t, harness.EventPostToolUseFailure, payload)
	if len(recallQueries) == 0 {
		t.Error("the failure control did not search")
	}
}

// Each harness's own memory tool names match (Claude Code's
// mcp__plugin_backsight_memory__memory_*, Codex's mcp__backsight__memory_*,
// Vibe's mcp_backsight.memory_*); a foreign server's memory_* tools, in
// either name form, never do.
func TestMemoryToolNameForms(t *testing.T) {
	for _, name := range []string{
		"mcp__plugin_backsight_memory__memory_search", "mcp__plugin_backsight_memory__memory_read", "mcp__plugin_backsight_memory__memory_store", "mcp__plugin_backsight_memory__memory_credit",
		"mcp__backsight__memory_search", "mcp__backsight__memory_read", "mcp__backsight__memory_store", "mcp__backsight__memory_credit",
		"mcp_backsight.memory_search", "mcp_backsight.memory_read", "mcp_backsight.memory_store", "mcp_backsight.memory_credit",
	} {
		if !memoryToolRE.MatchString(name) {
			t.Errorf("%q does not match", name)
		}
	}
	for _, name := range []string{
		"mcp_backsight.other", "memory_search", "mcp__backsight__memory", "mcp_backsight.memory_searchx",
		// A foreign server's memory tools, in both name forms, never match.
		"mcp__foo__memory_search", "mcp_foo.memory_search", "mcp__user-memory__memory_store", "mcp__plugin_other_memory__memory_credit", "fake__backsight__memory_search",
	} {
		if memoryToolRE.MatchString(name) {
			t.Errorf("%q matches", name)
		}
	}
}

// A post_agent payload's response_text reaches the stop handler as the
// last assistant message (0104 D3's stop row).
func TestVibeStopReadsTheResponseText(t *testing.T) {
	home := hookHome(t)
	payload := map[string]any{
		"session_id":        "s1",
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "post_agent",
		"agent_name":        "default",
		"turn_id":           "turn-1",
		"response_text":     "Billing keeps PostgreSQL 16.",
	}
	vibeFire(t, harness.EventStop, payload)
	st, _ := sessions(home).Load("s1")
	if st.LastAssistant != "Billing keeps PostgreSQL 16." {
		t.Errorf("last assistant %q", st.LastAssistant)
	}
}

// A fork is a main session, not a subagent (block 6, source-verified: the
// wheel sets a fork's parent_session_id to its source's — its _host.py's
// fork path — so the parent field alone does not identify a child; a
// child's session id always carries the child- prefix its
// _subagents/_operations.py derives it with, which no UUID-shaped root or
// fork id has). A fork's prompt recalls, and neither subagent row answers
// it. 0104 D3's parent guard, amended — pending author sign-off.
func TestVibeForkIsAMainSession(t *testing.T) {
	home := hookHome(t)
	fork := map[string]any{
		"session_id":        "2bd7710c-9e4a-4f18-8c3d-5ee2a1b0c777",
		"parent_session_id": "1da1eefb-ae6d-8504-aa5b-51a30828f0b7",
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "default",
		"turn_id":           "turn-0000000000000001",
		"input_kind":        "user",
		"prompt":            "Say hello and stop.",
	}
	// The fork's prompt is a prompt of its own session: counted, not
	// skipped as a subagent's task.
	vibeFire(t, harness.EventUserPromptSubmit, fork)
	st, _ := sessions(home).Load("2bd7710c-9e4a-4f18-8c3d-5ee2a1b0c777")
	if st.Prompts != 1 {
		t.Errorf("a fork's prompt was not counted: %d", st.Prompts)
	}
	if out := vibeFire(t, harness.EventSubagentStart, fork); out != nil {
		t.Errorf("a fork's turn got the subagent guide: %s", out)
	}
	fork["hook_event_name"] = "post_agent"
	fork["response_text"] = "done"
	if out := vibeFire(t, harness.EventSubagentStop, fork); out != nil {
		t.Errorf("a fork's post_agent got a subagent-stop answer: %s", out)
	}
	st, _ = sessions(home).Load("2bd7710c-9e4a-4f18-8c3d-5ee2a1b0c777")
	if st.SubagentGuided {
		t.Error("a fork's state carries the subagent guide mark")
	}
	if len(st.Subagents) != 0 {
		t.Errorf("a fork was recorded as a running subagent: %v", st.Subagents)
	}
}

// A Vibe child is recorded as running under its own session id (0104 D3's
// deviation list: the child session id replaces agent_id, which Vibe
// payloads never carry) — in its own state, which its payloads name — and
// leaves it at its post_agent (block 6's re-keying of the AgentID-keyed
// maps).
func TestVibeChildSubagentRecordedAndStopped(t *testing.T) {
	home := hookHome(t)
	const childID = "child-64fc103b3a23033621ccd38e"
	child := map[string]any{
		"session_id":        childID,
		"parent_session_id": "1da1eefb-ae6d-8504-aa5b-51a30828f0b7",
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_agent",
		"agent_name":        "explore",
		"turn_id":           childID + ":turn:1",
		"input_kind":        "user",
		"prompt":            "Say hello and stop.",
	}
	if out := vibeFire(t, harness.EventSubagentStart, child); out == nil {
		t.Fatal("the child's first turn got no guide")
	}
	st, _ := sessions(home).Load(childID)
	if _, ok := st.Subagents[childID]; !ok {
		t.Errorf("the child was not recorded as running under its own session id: %v", st.Subagents)
	}
	if _, ok := st.SubagentFrom[childID]; !ok {
		t.Errorf("the child's journal mark was not recorded: %v", st.SubagentFrom)
	}
	// The parent's state records nothing: on Vibe the child's payloads
	// name the child's own session, and its calls reach the server under
	// it (0104 D4) — per-child-session isolation, not the parent's maps.
	pst, _ := sessions(home).Load("1da1eefb-ae6d-8504-aa5b-51a30828f0b7")
	if len(pst.Subagents) != 0 {
		t.Errorf("the parent's state records the child: %v", pst.Subagents)
	}
	// The child's post_agent stops it: the record goes.
	child["hook_event_name"] = "post_agent"
	child["response_text"] = "done after spawn"
	vibeFire(t, harness.EventSubagentStop, child)
	st, _ = sessions(home).Load(childID)
	if len(st.Subagents) != 0 {
		t.Errorf("the child still runs after its post_agent: %v", st.Subagents)
	}
	if len(st.SubagentFrom) != 0 {
		t.Errorf("the child's journal mark outlived its stop: %v", st.SubagentFrom)
	}
}

// A Vibe child's memory search is not the main thread's (block 6's
// re-keying of postToolUse's AgentID-keyed flag): it marks no seen set
// and no searched flag in the state its payload names, where the main
// session's same call does.
func TestVibeChildSearchIsNotTheMainThreads(t *testing.T) {
	home := hookHome(t)
	const id = "0b4c2a52-1111-2222-3333-444455556666"
	const childID = "child-64fc103b3a23033621ccd38e"
	search := func(sessionID string, parent any) map[string]any {
		return map[string]any{
			"session_id":        sessionID,
			"parent_session_id": parent,
			"cwd":               filepath.Join(home, "billing"),
			"hook_event_name":   "post_tool",
			"tool_name":         "mcp_backsight.memory_search",
			"tool_call_id":      "typescript:3:call_fake_ts:0:tool:0",
			"tool_input":        map[string]any{"queries": []any{"billing"}},
			"tool_status":       "success",
			"tool_output":       nil,
			"tool_output_text":  "1. Billing keeps PostgreSQL 16 (" + id + ")",
			"tool_error":        nil,
			"duration_ms":       5,
		}
	}
	vibeFire(t, harness.EventPostToolUse, search(childID, "1da1eefb-ae6d-8504-aa5b-51a30828f0b7"))
	st, _ := sessions(home).Load(childID)
	if slices.Contains(st.Seen, id) {
		t.Errorf("a child's search marked the seen set: %v", st.Seen)
	}
	if st.TurnSearched {
		t.Error("a child's search set the searched flag")
	}
	// The control: the main session's same call marks both.
	vibeFire(t, harness.EventPostToolUse, search("s1", nil))
	mst, _ := sessions(home).Load("s1")
	if !slices.Contains(mst.Seen, id) || !mst.TurnSearched {
		t.Errorf("the main session's search marked nothing: seen %v searched %v", mst.Seen, mst.TurnSearched)
	}
}
