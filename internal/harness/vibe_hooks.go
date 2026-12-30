package harness

import "slices"

// Vibe's hook decoding and answers: block 4
// (https://github.com/Barben360/backsight/issues/506), 0104 D3 (ruled).
// The event map below is the contract block 3 generates the plugin's
// ai.mistral.vibe/hooks.toml from and block 4 handles; the decoding and
// answer methods are stubs until block 4.

// VibeEvent is one Vibe hook backsight wires: Vibe's event name and
// matcher (the TOML string, C15 §3's observed grammar), the backsight
// event (Event*) its handler runs, and the handler's timeout in seconds
// (SPEC §6.2's handler budgets; Vibe's default, 60 s, is never left —
// block 4 confirms the values against the recorded payloads).
type VibeEvent struct {
	Name, Matcher, Event string
	Timeout              int
	// ParentSession guards a subagent row: the handler runs only for a
	// payload whose parent_session_id is set. Vibe has no SubagentStart/
	// SubagentStop events; a child's pre_agent/post_agent carry
	// parent_session_id, and the reserved alias main never matches a
	// subagent, so the child rows match * and guard on the parent
	// (0104 D3's subagent rows).
	ParentSession bool
	// ToolStatus filters a row on the payload's tool_status (the
	// post-tool-use-failure row: Vibe fires post_tool for a failed call
	// too, unlike Codex, C15 §3).
	ToolStatus string
}

// vibeEvents is 0104 D3's table, ruled. Not wired: pre_llm, post_llm
// (too fine-grained) and notification (background-only; its
// approval_requested stays observable for doctor, 0104 D3).
var vibeEvents = []VibeEvent{
	// session-start: guide + briefing; one row, the source matcher
	// covers startup, resume, clear and fork (SPEC §6.2's 10 s/5 s
	// budgets: the startup budget here, block 4 splits if a fixture
	// shows resume needs its own row).
	{Name: "session_start", Matcher: "re:startup|resume|clear|fork", Event: EventSessionStart, Timeout: 10},
	// user-prompt-submit: recall, main sessions only (main never matches
	// a subagent).
	{Name: "pre_agent", Matcher: "main", Event: EventUserPromptSubmit, Timeout: 25},
	// subagent-start: the child's first pre_agent (short guide), guarded
	// on the parent session. The row fires on EVERY child pre_agent; the
	// handler dedupes (only the first turn is the start signal) — block 4.
	{Name: "pre_agent", Matcher: "*", Event: EventSubagentStart, Timeout: 5, ParentSession: true},
	// pre-tool-use: the question gate (ask_user_question is disabled by
	// default in the local runtime, C15 §7 — the gate may never fire) and
	// the identity injection into the memory tools' arguments (0104 D4).
	{Name: "pre_tool", Matcher: "re:ui\\.ask_user_question|ask_user_question|ui_ask_user_question", Event: EventPreToolUse, Timeout: 10},
	{Name: "pre_tool", Matcher: vibeToolPrefix + "*", Event: EventPreToolUse, Timeout: 10},
	// post-tool-use: show and credit journaling, and the failure pitfalls
	// on a failed call (tool_status failure, 0104 D3).
	{Name: "post_tool", Matcher: vibeToolPrefix + "*", Event: EventPostToolUse, Timeout: 2},
	{Name: "post_tool", Matcher: vibeToolPrefix + "*", Event: EventPostToolUseFailure, Timeout: 2, ToolStatus: "failure"},
	// subagent-stop: the child's post_agent (report + end-of-turn check),
	// guarded on the parent session; fires on every child post_agent, the
	// handler dedupes per turn — block 4.
	{Name: "post_agent", Matcher: "*", Event: EventSubagentStop, Timeout: 5, ParentSession: true},
	// stop: the end-of-turn credit check, main sessions only; the deny
	// rejects the completion and injects the reason (C15 §3).
	{Name: "post_agent", Matcher: "main", Event: EventStop, Timeout: 5},
	// session-end: the detached retain flush (background, output ignored).
	{Name: "session_end", Matcher: "re:exit|clear|other", Event: EventSessionEnd, Timeout: 1},
}

// Events are the Vibe hooks backsight wires, in hooks.toml's order.
func (Vibe) Events() []VibeEvent { return slices.Clone(vibeEvents) }

// DecodeHook reads a Vibe hook event: Vibe's field names (C15 §3's
// payload table), the Vibe-only ones into HookInput's ParentSessionID,
// AgentName and ToolStatus. Block 4.
func (Vibe) DecodeHook(event string, raw []byte) (HookInput, error) {
	return HookInput{}, vibeNotYet("hook input")
}

// EncodeHook writes the answer Vibe reads: decision/system_message and
// hook_specific_output (additional_context, the pre_tool tool_input
// rewrite, 0104 D4), every injected text under a cap block 4 measures
// (C15 §3 left it unmeasured). Block 4; nothing until then (a hook prints
// nothing).
func (Vibe) EncodeHook(out HookOutput) []byte { return nil }

// PairsBySession: whether Vibe's hooks record their session under its id
// for the memory server to find. Block 4/5; false until then (Vibe is
// off, so nothing asks).
func (Vibe) PairsBySession(goos string) bool { return false }

// PairsByPID: whether hooks record their session under the tool's process
// id. Block 4/5; false until then.
func (Vibe) PairsByPID() bool { return false }

// QuestionTool is Vibe's question tool, ask_user_question (qualified
// ui.ask_user_question), which the question gate's pre_tool row matches.
// It is disabled by default in the local runtime (C15 §7), so the gate
// may never fire; block 4 confirms with it enabled. "" until block 4.
func (Vibe) QuestionTool() string { return "" }
