package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// vibe_hooks.go's ledger: block 4, https://github.com/Barben360/backsight/issues/506.
func init() {
	vibeOwns("vibe_hooks.go", vibePart{over: true,
		done: []string{"Events", "DecodeHook", "EncodeHook", "PairsBySession", "PairsByPID", "QuestionTool", "MachinePrompt"}})
}

// Block 4 is over: no stub of vibe_hooks.go is left.
func TestVibeHooksHaveNoStubs(t *testing.T) {
	if p := vibeParts["vibe_hooks.go"]; !p.over || len(p.stubs) != 0 {
		t.Errorf("vibe_hooks.go: over %v, stubs %v", p.over, p.stubs)
	}
}

// vibeFixture is the hook payload Vibe 3.2.9 sent, by fixture name.
func vibeFixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var in map[string]any
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return in
}

// vibeFixtureNames are the recorded payloads, without ".json" (the
// answers/ examples are not payloads).
func vibeFixtureNames(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", "*.json"))
	var out []string
	for _, f := range files {
		out = append(out, strings.TrimSuffix(filepath.Base(f), ".json"))
	}
	return out
}

// str is a fixture field as a string, "" when absent or null.
func str(f map[string]any, key string) string {
	if v, ok := f[key].(string); ok {
		return v
	}
	return ""
}

// Every payload Vibe sent decodes, each recorded field into its HookInput
// field (the Vibe-only ones included: parent_session_id, agent_name,
// tool_status, input_kind). pre_tool and post_tool carry no turn_id, so
// their TurnID stays zero (0104's hook-input row).
func TestVibeDecodesEveryRecordedPayload(t *testing.T) {
	names := vibeFixtureNames(t)
	if len(names) < 10 {
		t.Fatalf("%d fixtures", len(names))
	}
	for _, name := range names {
		raw, _ := os.ReadFile(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", name+".json"))
		in, err := Vibe{}.DecodeHook("", raw)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		want := vibeFixture(t, name)
		got := map[string]any{
			"session_id": in.SessionID, "transcript_path": in.TranscriptPath, "cwd": in.Cwd,
			"parent_session_id": in.ParentSessionID, "source": in.Source, "agent_name": in.AgentName,
			"model": in.Model, "turn_id": in.TurnID, "input_kind": in.InputKind,
			"tool_name": in.ToolName, "tool_call_id": in.ToolUseID, "tool_status": in.ToolStatus,
			"response_text": in.LastAssistantMessage, "reason": in.Reason, "tool_error": in.Error,
		}
		for k, v := range got {
			if w := str(want, k); w != v {
				t.Errorf("%s: %s %q, recorded %q", name, k, v, w)
			}
		}
		// The prompt: a user turn's typed text; a context turn's machine
		// context reads as the prompt, marked by input_kind.
		wantPrompt := str(want, "prompt")
		if str(want, "input_kind") == InputKindContext {
			wantPrompt = str(want, "context")
		}
		if in.Prompt != wantPrompt {
			t.Errorf("%s: prompt %q, recorded %q", name, in.Prompt, wantPrompt)
		}
		if w, ok := want["tool_input"]; ok {
			var back any
			if json.Unmarshal(in.ToolInput, &back) != nil || !reflect.DeepEqual(back, w) {
				t.Errorf("%s: tool_input %s", name, in.ToolInput)
			}
		}
		// The result text: tool_output_text when present (tool_output is
		// null on an MCP call), else the structured tool_output.
		if text := str(want, "tool_output_text"); text != "" {
			// ToolResponse carries the text rendering as a JSON string.
			var back string
			if json.Unmarshal(in.ToolResponse, &back) != nil || back != text {
				t.Errorf("%s: tool response %s, recorded text %q", name, in.ToolResponse, text)
			}
		} else if out, ok := want["tool_output"]; ok && out != nil {
			var back any
			if json.Unmarshal(in.ToolResponse, &back) != nil || !reflect.DeepEqual(back, out) {
				t.Errorf("%s: tool response %s", name, in.ToolResponse)
			}
		}
		// A tool event carries no turn: TurnID stays zero.
		if strings.HasPrefix(name, "pre_tool") || strings.HasPrefix(name, "post_tool") {
			if in.TurnID != "" {
				t.Errorf("%s: turn_id %q, none recorded", name, in.TurnID)
			}
		}
	}
	if _, err := (Vibe{}).DecodeHook("", []byte("not json")); err == nil {
		t.Error("junk decoded")
	}
}

// The session_start fixture pair is one session (the resume continues the
// startup's), with the source the matcher rows cover (0104's hook-input
// row).
func TestVibeSessionStartPairIsOneSession(t *testing.T) {
	startup := vibeFixture(t, "session_start.startup")
	resume := vibeFixture(t, "session_start.resume")
	if startup["session_id"] != resume["session_id"] {
		t.Errorf("startup %v, resume %v: not one session", startup["session_id"], resume["session_id"])
	}
	if str(startup, "source") != "startup" || str(resume, "source") != "resume" {
		t.Errorf("sources %q, %q", str(startup, "source"), str(resume, "source"))
	}
	for _, name := range []string{"session_start.startup", "session_start.resume"} {
		raw, _ := os.ReadFile(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", name+".json"))
		in, err := Vibe{}.DecodeHook("", raw)
		if err != nil || in.SessionID != str(startup, "session_id") || in.Source != str(vibeFixture(t, name), "source") {
			t.Errorf("%s: %+v, %v", name, in, err)
		}
	}
}

// EncodeHook writes the recorded answer shapes (hooks/answers/*.out.json):
// additional_context under hook_specific_output, the banner as
// system_message, and decision deny with the reason — which pre_tool reads
// as refusing the call and post_agent as rejecting the completion.
func TestVibeEncodeHookShapes(t *testing.T) {
	answer := func(t *testing.T, name string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "testdata", "vibe", "3.2.9", "hooks", "answers", name+".out.json"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return m
	}
	encoded := func(out HookOutput) map[string]any {
		raw := Vibe{}.EncodeHook(out)
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("encoded %q: %v", raw, err)
		}
		return m
	}
	for _, tc := range []struct {
		name string
		out  HookOutput
		want string
	}{
		{"pre_agent.additional_context", HookOutput{Event: EventUserPromptSubmit, Context: "RECALL-MARKER-456"}, "pre_agent.additional_context"},
		{"session_start.additional_context", HookOutput{Event: EventSessionStart, Context: "BRIEFING-MARKER-123"}, "session_start.additional_context"},
		{"pre_tool.deny", HookOutput{Event: EventPreToolUse, Deny: "DENY-MARKER-789"}, "pre_tool.deny"},
		{"post_agent.deny", HookOutput{Event: EventStop, Block: "CREDIT-MARKER-000: call memory_credit before ending"}, "post_agent.deny"},
	} {
		if got := encoded(tc.out); !reflect.DeepEqual(got, answer(t, tc.want)) {
			t.Errorf("%s: encoded %v, recorded %v", tc.name, got, answer(t, tc.want))
		}
	}
	// The banner rides along as system_message, uncolored.
	withBanner := encoded(HookOutput{Event: EventSessionStart, Context: "c", Banner: "b"})
	if withBanner["system_message"] != "b" {
		t.Errorf("banner: %v", withBanner)
	}
	if got := withBanner["hook_specific_output"].(map[string]any)["additional_context"]; got != "c" {
		t.Errorf("context with banner: %v", got)
	}
	// A Block or Deny wins over Context, Banner and ToolInput
	// (HookOutput's contract, as Claude's EncodeHook reads it): the
	// answer is the decision alone.
	for _, out := range []HookOutput{
		{Event: EventStop, Context: "c", Banner: "b", Block: "blk"},
		{Event: EventPreToolUse, Context: "c", Banner: "b", Deny: "dny"},
		{Event: EventPreToolUse, Deny: "dny", ToolInput: json.RawMessage(`{"a":1}`)},
	} {
		got := encoded(out)
		if len(got) != 2 || got["decision"] != "deny" {
			t.Errorf("%+v: decision did not win: %v", out, got)
		}
	}
	// Nothing to say prints nothing, which passes.
	if raw := (Vibe{}).EncodeHook(HookOutput{Event: EventStop}); raw != nil {
		t.Errorf("empty answer printed %q", raw)
	}
}

// Every injected text stays under VibeTextMax (0104's cap row, measured in
// block 4): whole while it fits, else cut at the last fitting line with
// vibeCut, never splitting a UTF-8 character.
func TestVibeEncodeHookCapsInjectedTexts(t *testing.T) {
	fitting := strings.Repeat("a", VibeTextMax)
	if got := fitVibe(fitting); got != fitting {
		t.Errorf("fitting text changed: %d bytes", len(got))
	}
	long := strings.Repeat("line\n", VibeTextMax/4) // over the cap, on line boundaries
	cut := fitVibe(long)
	if len(cut) > VibeTextMax {
		t.Errorf("cut is %d bytes, over the cap", len(cut))
	}
	if !strings.HasSuffix(cut, vibeCut) {
		t.Errorf("cut has no marker: %q", cut[len(cut)-10:])
	}
	prefix := strings.TrimSuffix(cut, vibeCut)
	if !strings.HasPrefix(long, prefix) || len(prefix) >= len(long) || long[len(prefix)] != '\n' {
		t.Errorf("cut not at a line boundary: %q...", prefix[len(prefix)-20:])
	}
	// A single over-long line is cut at a character, not a rune split.
	one := strings.Repeat("é", VibeTextMax) // 2 bytes each
	cut = fitVibe(one)
	if len(cut) > VibeTextMax || !utf8.ValidString(cut) || !strings.HasSuffix(cut, vibeCut) {
		t.Errorf("utf-8 cut: %d bytes, valid %v", len(cut), utf8.ValidString(cut))
	}
	// The cap applies to what EncodeHook emits.
	raw := (Vibe{}).EncodeHook(HookOutput{Event: EventUserPromptSubmit, Context: long})
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("encoded: %v", err)
	}
	ctx := m["hook_specific_output"].(map[string]any)["additional_context"].(string)
	if len(ctx) > VibeTextMax {
		t.Errorf("encoded context is %d bytes", len(ctx))
	}
	// The banner is capped too.
	raw = (Vibe{}).EncodeHook(HookOutput{Event: EventSessionStart, Banner: long})
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("encoded banner: %v", err)
	}
	if banner := m["system_message"].(string); len(banner) > VibeTextMax {
		t.Errorf("encoded banner is %d bytes", len(banner))
	}
}

// QuestionTool is the qualified ui.ask_user_question the gate matches
// exactly; PairsBySession records under the session id, PairsByPID never.
func TestVibeQuestionToolAndPairing(t *testing.T) {
	if q := (Vibe{}).QuestionTool(); q != "ui.ask_user_question" {
		t.Errorf("question tool %q", q)
	}
	if !(Vibe{}).PairsBySession("linux") || !(Vibe{}).PairsBySession("windows") {
		t.Error("PairsBySession false")
	}
	if (Vibe{}).PairsByPID() {
		t.Error("PairsByPID true")
	}
}

// MachinePrompt knows Vibe's own machine-written texts: the runtime
// notification and the compaction handoff's preamble; a human prompt is
// not one.
func TestVibeMachinePrompts(t *testing.T) {
	for _, p := range []string{
		"Runtime notification:\n{\"id\":\"subagent:child-1:explore:1:completed\"}",
		"You are continuing a trajectory after a context compaction.\n\nHere are some of the most recent previous user messages",
		"  Runtime notification: {}",
	} {
		if !(Vibe{}).MachinePrompt(p) {
			t.Errorf("not seen as machine: %q", p[:40])
		}
	}
	for _, p := range []string{"say hello", "fix the bug in main.go", ""} {
		if (Vibe{}).MachinePrompt(p) {
			t.Errorf("seen as machine: %q", p)
		}
	}
}
