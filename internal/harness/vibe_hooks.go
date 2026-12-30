package harness

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Vibe's hook decoding and answers: block 4
// (https://github.com/Barben360/backsight/issues/506), 0104 D3 (ruled).
// The event map below is the contract block 3 generates the plugin's
// ai.mistral.vibe/hooks.toml from and this file handles.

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
	// budgets: the startup budget here; the recorded startup/resume
	// pair shares the row, no split needed).
	{Name: "session_start", Matcher: "re:startup|resume|clear|fork", Event: EventSessionStart, Timeout: 10},
	// user-prompt-submit: recall, main sessions only (main never matches
	// a subagent).
	{Name: "pre_agent", Matcher: "main", Event: EventUserPromptSubmit, Timeout: 25},
	// subagent-start: the child's first pre_agent (short guide), guarded
	// on the parent session. The row fires on EVERY child pre_agent; the
	// handler dedupes (only the first turn is the start signal).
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
	// handler dedupes per turn.
	{Name: "post_agent", Matcher: "*", Event: EventSubagentStop, Timeout: 5, ParentSession: true},
	// stop: the end-of-turn credit check, main sessions only; the deny
	// rejects the completion and injects the reason (C15 §3).
	{Name: "post_agent", Matcher: "main", Event: EventStop, Timeout: 5},
	// session-end: the detached retain flush (background, output ignored).
	{Name: "session_end", Matcher: "re:exit|clear|other", Event: EventSessionEnd, Timeout: 1},
}

// Events are the Vibe hooks backsight wires, in hooks.toml's order.
func (Vibe) Events() []VibeEvent { return slices.Clone(vibeEvents) }

// vibeHookInput is the event JSON Vibe 3.2.9 sends (C15 §3's payload
// table, the recorded hooks/*.json, and block 4's subagent recordings):
// the common fields (session_id, transcript_path — a directory, cwd,
// parent_session_id, hook_event_name), then per event: session_start's
// source, agent_name and model; pre_agent's agent_name, turn_id,
// input_kind and prompt — or context, for a turn that starts on machine
// context; a tool call's qualified tool_name, composite tool_call_id and
// tool_input, and post_tool's tool_status, tool_output, tool_output_text,
// tool_error and duration_ms; post_agent's agent_name, turn_id and
// response_text; session_end's reason. pre_tool and post_tool carry no
// turn_id and no agent_name.
type vibeHookInput struct {
	SessionID       string          `json:"session_id"`
	TranscriptPath  string          `json:"transcript_path"`
	Cwd             string          `json:"cwd"`
	ParentSessionID string          `json:"parent_session_id"`
	Source          string          `json:"source"`
	AgentName       string          `json:"agent_name"`
	Model           string          `json:"model"`
	TurnID          string          `json:"turn_id"`
	InputKind       string          `json:"input_kind"`
	Prompt          string          `json:"prompt"`
	Context         string          `json:"context"`
	ToolName        string          `json:"tool_name"`
	ToolCallID      string          `json:"tool_call_id"`
	ToolInput       json.RawMessage `json:"tool_input"`
	ToolStatus      string          `json:"tool_status"`
	ToolOutput      json.RawMessage `json:"tool_output"`
	ToolOutputText  string          `json:"tool_output_text"`
	ToolError       *string         `json:"tool_error"`
	ResponseText    string          `json:"response_text"`
	Reason          string          `json:"reason"`
}

// DecodeHook reads a Vibe hook event: Vibe's field names into HookInput,
// the Vibe-only ones into ParentSessionID, AgentName, ToolStatus and
// InputKind. A context turn (input_kind "context") carries no prompt,
// only the machine context text: it reads as the Prompt, and InputKind
// marks it machine-written so no recall answers it. A post_tool's
// ToolResponse is its tool_output_text — the result's text rendering,
// which is what the show and credit journaling reads (tool_output is
// null on an MCP call, the recorded post_tool.mcp.json) — falling back
// to the structured tool_output when the text is empty. Vibe sends no
// prompt_id, agent_id, agent_type, stop_hook_active or interrupt flag.
func (Vibe) DecodeHook(_ string, raw []byte) (HookInput, error) {
	var in vibeHookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return HookInput{}, err
	}
	prompt := in.Prompt
	if in.InputKind == InputKindContext {
		prompt = in.Context
	}
	response := in.ToolOutput
	if in.ToolOutputText != "" {
		// The result's text rendering as a JSON string, so ToolResponse is
		// valid JSON like every other harness stores (responseText reads
		// the string back).
		b, _ := json.Marshal(in.ToolOutputText)
		response = b
	}
	errText := ""
	if in.ToolError != nil {
		errText = *in.ToolError
	}
	return HookInput{
		SessionID:            in.SessionID,
		TranscriptPath:       in.TranscriptPath,
		Cwd:                  in.Cwd,
		Source:               in.Source,
		Prompt:               prompt,
		ToolName:             in.ToolName,
		ToolInput:            in.ToolInput,
		ToolResponse:         response,
		LastAssistantMessage: in.ResponseText,
		Reason:               in.Reason,
		Error:                errText,
		TurnID:               in.TurnID,
		ToolUseID:            in.ToolCallID,
		Model:                in.Model,
		ParentSessionID:      in.ParentSessionID,
		AgentName:            in.AgentName,
		ToolStatus:           in.ToolStatus,
		InputKind:            in.InputKind,
	}, nil
}

// VibeTextMax is the most bytes of one injected text (context, a stop's
// block, a denial) a Vibe answer carries. Measured in block 4 (C15's open
// point): a 200 KB additional_context lands verbatim in the user message;
// past Vibe's context budget the session auto-compacts and the injected
// text is summarized away (a ~1 MB user message compacted before the
// first request, the recorded b4-n9800 run); at 1,000,000 bytes of hook
// stdout _read_capped truncates the answer, the JSON stops parsing and
// the hook fails open, dropping the text silently
// (_MAX_HOOK_OUTPUT_BYTES, _hook_process.py). 100,000 bytes keeps a
// 10x margin under the hard drop and far under any real context window,
// against backsight's own texts of at most ~1.6 KB.
const VibeTextMax = 100_000

// vibeCut ends a text cut at VibeTextMax.
const vibeCut = "\n…"

// EncodeHook writes the answer Vibe reads (_hook_runner.py's
// interpreters): hook_specific_output.additional_context for text added
// to the model's context, hook_specific_output.tool_input for a pre-tool
// rewrite (the identity injection, 0104 D4 — the only emitter is
// injectSession), system_message for a banner shown to the user, and
// decision deny with a reason — which pre_tool reads as refusing the
// call and post_agent as rejecting the completion, injecting the reason
// as a user message and continuing the turn (C15 §3, the recorded
// messages-post-agent-deny.json). Like Claude's, a Block or Deny wins
// over Context, Banner and ToolInput (HookOutput's contract): the answer
// is the decision alone. Every injected text is cut to VibeTextMax
// bytes, banner included. An empty answer prints nothing, which passes.
func (Vibe) EncodeHook(out HookOutput) []byte {
	out.Context, out.Block, out.Deny, out.Banner = fitVibe(out.Context), fitVibe(out.Block), fitVibe(out.Deny), fitVibe(out.Banner)
	switch {
	case out.Block != "":
		raw, _ := json.Marshal(map[string]string{"decision": "deny", "reason": out.Block})
		return raw
	case out.Deny != "":
		raw, _ := json.Marshal(map[string]string{"decision": "deny", "reason": out.Deny})
		return raw
	}
	hso := map[string]any{}
	if out.Context != "" {
		hso["additional_context"] = out.Context
	}
	if len(out.ToolInput) > 0 {
		hso["tool_input"] = out.ToolInput
	}
	obj := map[string]any{}
	if len(hso) > 0 {
		obj["hook_specific_output"] = hso
	}
	if out.Banner != "" {
		obj["system_message"] = out.Banner
	}
	if len(obj) == 0 {
		return nil
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		// A ToolInput holding invalid JSON cannot be printed: answer
		// nothing, which passes. Unreachable today — injectSession only
		// emits json.Marshal output — but deliberate, not ignored.
		return nil
	}
	return raw
}

// fitVibe is s within VibeTextMax bytes: whole as long as it fits, else
// cut at the last line that fits (at a character when that line is the
// first), then vibeCut.
func fitVibe(s string) string {
	if len(s) <= VibeTextMax {
		return s
	}
	n := VibeTextMax - len(vibeCut)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	cut := s[:n]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	return cut + vibeCut
}

// PairsBySession: Vibe's hooks record their session under its id (the
// payload's session_id), where the memory server finds it from each
// call's injected identity (0104 D4, block 5) — no harness pid reaches
// a Vibe hook's environment (the recorded hook env), so the process
// tree never pairs.
func (Vibe) PairsBySession(goos string) bool { return true }

// PairsByPID: never. No pid variable reaches a Vibe hook (the recorded
// env carries VIBE_HOME, VIBE_APP_SERVER_BIN and VIBE_AUTH_MECHANISM
// beside the scrubbed environment), and the server pairs from the
// call's identity, not the process tree.
func (Vibe) PairsByPID() bool { return false }

// vibeQuestionTool is Vibe's question tool, qualified ui.ask_user_question
// (USER_QUESTION in _provided_tools.py: the ui group's ask_user_question),
// which the question gate's pre_tool row matches. The tool is absent from
// the local runtime by default (C15 §7; the recorded effective config
// lists ask_user_question in disabled_tools, and block 4 confirmed
// tools.ui is undefined in a headless run's sandbox), so the gate may
// never fire; the matcher also covers the bare forms.
const vibeQuestionTool = "ui.ask_user_question"

// QuestionTool is Vibe's question tool, which the gate's PreToolUse
// matches exactly (0104 D3's row).
func (Vibe) QuestionTool() string { return vibeQuestionTool }

// vibeMachineRE: a prompt Vibe wrote itself, not the user: the runtime
// notification a completed subagent (or another event) hands the parent
// ("Runtime notification: {…}", the recorded b4-sub run), and the
// compaction handoff's preamble (_conversation_summary.py's
// _PREVIOUS_USER_MESSAGES_PREAMBLE). A turn that starts on queued
// context carries no typed prompt at all — InputKindContext marks it,
// and the prompt handler skips it there; this filter keeps a
// machine-written text that arrives as a user-kind prompt out of a
// recall.
var vibeMachineRE = regexp.MustCompile(`^\s*(?:Runtime notification:|You are continuing a trajectory after a context compaction\.)`)

// MachinePrompt reports a prompt Vibe wrote itself (vibeMachineRE), beside
// the ones machineRE knows.
func (Vibe) MachinePrompt(prompt string) bool { return vibeMachineRE.MatchString(prompt) }
