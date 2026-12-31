package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/paths"
)

// verify --vibe (block 9, https://github.com/Barben360/backsight/issues/511):
// Mistral Vibe's hooks run as Vibe runs them (`hook --harness vibe <event>`,
// Vibe-shaped events, as recorded in internal/testdata/vibe/3.2.9/hooks/),
// the memory server as Vibe starts it (`mcp --harness vibe`), its calls
// naming their session in the hook-injected _backsight_session argument
// (0104 D4), then the same scratch-bank round trip.

// vibeSyntheticInput is a synthetic Vibe event for the row e, as Vibe 3.2.9
// sends it (the recorded hooks/*.json): a session of its own in an empty
// directory, a prompt too short to recall, a transcript that does not exist,
// so no hook sends or stores anything. A subagent row's payload names its
// parent and a child- session id (vibeChild reads both), a failed call's its
// tool_status; pre_tool and post_tool carry no turn_id and no agent_name,
// as Vibe sends them.
func vibeSyntheticInput(e harness.VibeEvent, sid, turn, dir string) []byte {
	in := map[string]any{
		"session_id":        sid,
		"cwd":               dir,
		"hook_event_name":   e.Name,
		"transcript_path":   filepath.Join(dir, "logs", "session", sid),
		"parent_session_id": nil,
	}
	switch e.Event {
	case harness.EventSessionStart:
		in["source"], in["agent_name"], in["model"] = "startup", "default", "backsight-verify"
	case harness.EventUserPromptSubmit:
		in["agent_name"], in["turn_id"], in["input_kind"], in["prompt"] = "default", turn, "user", "backsight verify"
	case harness.EventSubagentStart:
		in["session_id"], in["parent_session_id"] = "child-"+sid, sid
		in["agent_name"], in["turn_id"], in["input_kind"], in["prompt"] = "explore", turn, "user", "backsight verify"
	case harness.EventPreToolUse:
		in["tool_name"], in["tool_call_id"], in["tool_input"] = vibe.ToolNames()[0], "backsight-verify-call-1", map[string]any{"query": "verify"}
	case harness.EventPostToolUse:
		in["tool_name"], in["tool_call_id"], in["tool_input"] = vibe.ToolNames()[0], "backsight-verify-call-2", map[string]any{"query": "verify"}
		in["tool_status"], in["tool_output_text"] = "success", "nothing in memory\n"
	case harness.EventPostToolUseFailure:
		in["tool_name"], in["tool_call_id"], in["tool_input"] = vibe.ToolNames()[0], "backsight-verify-call-3", map[string]any{"query": "verify"}
		in["tool_status"], in["tool_output_text"], in["tool_error"] = "failure", "The provided tool call failed", "The provided tool call failed"
	case harness.EventSubagentStop:
		in["session_id"], in["parent_session_id"] = "child-"+sid, sid
		in["agent_name"], in["turn_id"], in["response_text"] = "explore", turn, "done"
	case harness.EventStop:
		in["agent_name"], in["turn_id"], in["response_text"] = "default", turn, "done"
	case harness.EventSessionEnd:
		in["reason"] = "other"
	}
	b, _ := json.Marshal(in)
	return b
}

// vibeQuestionInput is the question-gate row's payload: the same
// synthetic session, a call to Vibe's question tool (ui.ask_user_question)
// as the recorded payloads name it.
func vibeQuestionInput(sid, dir string) []byte {
	in := map[string]any{
		"session_id":        sid,
		"cwd":               dir,
		"hook_event_name":   "pre_tool",
		"transcript_path":   filepath.Join(dir, "logs", "session", sid),
		"parent_session_id": nil,
		"tool_name":         vibe.QuestionTool(),
		"tool_call_id":      "backsight-verify-call-0",
		"tool_input":        map[string]any{"questions": []any{map[string]any{"question": "backsight verify"}}},
	}
	b, _ := json.Marshal(in)
	return b
}

// vibeGateAnswer checks the question-gate row's contract on this fresh
// session (a counted prompt, no search): the answer denies once with the
// gate's reason alone — no recall, nothing shown.
func vibeGateAnswer() func([]byte) string {
	return func(raw []byte) string {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return "the gate's answer does not decode: " + err.Error()
		}
		if m["decision"] != "deny" || m["reason"] != instructions.GateReason {
			return fmt.Sprintf("the gate did not deny an unsearched question: %s", raw)
		}
		return ""
	}
}

// verifyVibeChecks runs each of Mistral Vibe's hook events once through the
// real supervisor — two rows sharing a backsight event run one handler, as
// Codex's do — and its memory server in Vibe's mode.
func verifyVibeChecks(ctx context.Context, sd paths.Dirs, shim string, env []string, work string, cfg config.Config, sid string, add func(verifyCheck)) {
	turn := "backsight-verify-turn-" + randomHex(4)
	seen := map[string]bool{}
	for _, e := range vibe.Events() {
		if seen[e.Event] { // the two pre_tool rows run one handler
			continue
		}
		seen[e.Event] = true
		var inspect []func([]byte) string
		if e.Event == harness.EventPreToolUse {
			// The row's own contract beyond a clean answer: the identity
			// injection (0104 D4) in the answer itself.
			inspect = append(inspect, vibePreToolAnswer(sid))
		}
		add(runVerifyHook(ctx, sd, shim, env, vibe.HookArgs(e.Event), e.Name, e.Event, e.Timeout, vibeSyntheticInput(e, sid, turn, work), sid, work, inspect...))
		if e.Event == harness.EventUserPromptSubmit {
			// The question-gate row shares the pre-tool-use handler with
			// the identity row (one backsight event, two Vibe rows, one
			// handler that dispatches on the tool name): run it once more
			// with a question-tool payload, which the memory payload
			// cannot reach. Here the turn has its counted prompt and no
			// search yet (no post_tool has run), so the gate denies with
			// its reason, once — the row's own contract.
			q := runVerifyHook(ctx, sd, shim, env, vibe.HookArgs(harness.EventPreToolUse), "pre_tool", harness.EventPreToolUse, 10, vibeQuestionInput(sid, work), sid, work, vibeGateAnswer())
			q.ID = "hook pre-tool-use question"
			add(q)
		}
	}
	add(verifyVibeMCP(ctx, shim, env, work, cfg.Feedback.Enabled, sid))
}

// vibePreToolAnswer checks a pre_tool answer against the identity
// injection's contract (0104 D4): hook_specific_output.tool_input gains
// _backsight_session naming the payload's own session, overwriting any
// model-supplied value, every other argument preserved. An answer
// without it would let every memory call fail closed on the absent
// field while verify still reported ok.
func vibePreToolAnswer(sid string) func([]byte) string {
	return func(raw []byte) string {
		if len(raw) == 0 {
			return "the pre_tool answer is empty: no _backsight_session injected"
		}
		var answer struct {
			HookSpecificOutput struct {
				ToolInput map[string]any `json:"tool_input"`
			} `json:"hook_specific_output"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			return "the pre_tool answer does not decode: " + err.Error()
		}
		got, _ := answer.HookSpecificOutput.ToolInput[harness.VibeCallSessionArg].(string)
		if got != sid {
			return fmt.Sprintf("the pre_tool answer injects _backsight_session=%q, want the payload's session %q", got, sid)
		}
		if q, _ := answer.HookSpecificOutput.ToolInput["query"].(string); q != "verify" {
			return fmt.Sprintf("the pre_tool answer altered the call's own arguments (query=%q)", q)
		}
		return ""
	}
}

// verifyVibeMCP starts the memory server as Vibe does and expects every
// memory tool (memory_credit only with feedback on); then, with feedback
// on, two memory_credit calls with verdict none check that the server
// takes each call's session from its hook-injected _backsight_session
// argument (0104 D4), as Vibe's pre-tool hook injects it: the call naming
// the session is noted, the one naming none is refused. Neither reaches
// the memory server: a none verdict is answered locally.
func verifyVibeMCP(ctx context.Context, shim string, env []string, dir string, feedbackOn bool, sid string) verifyCheck {
	c := verifyCheck{ID: "mcp"}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shim, vibe.MCPArgs()...)
	said := &lastPrinted{}
	cmd.Env, cmd.Dir, cmd.Stderr = env, dir, said
	start := time.Now()
	client := mcp.NewClient(&mcp.Implementation{Name: "backsight-verify", Version: buildinfo.Version}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		c.Status, c.Summary = "fail", "no MCP handshake: "+err.Error()+said.suffix()
		return c
	}
	defer func() { _ = sess.Close() }()
	list, err := sess.ListTools(ctx, nil)
	if err != nil {
		c.Status, c.Summary = "fail", "tools/list: "+err.Error()
		return c
	}
	var got []string
	for _, t := range list.Tools {
		got = append(got, t.Name)
	}
	for _, want := range vibe.ToolNames() {
		short := want[strings.LastIndex(want, ".")+1:]
		if !slices.Contains(got, short) && (feedbackOn || short != "memory_credit") {
			c.Status, c.Summary = "fail", fmt.Sprintf("tool %s missing (server lists %v)", short, got)
			return c
		}
	}
	identity := "the per-call session not checked (feedback is off: no memory_credit)"
	if feedbackOn {
		text, isErr, err := creditNoneVibe(ctx, sess, map[string]any{"verdict": "none", harness.VibeCallSessionArg: sid})
		if err != nil || isErr || !strings.HasPrefix(text, creditNonePrefix) {
			c.Status, c.Summary = "fail", "a call naming its session in _backsight_session was not taken as that session's: "+firstOf(err, text)
			return c
		}
		identity = "each call's session read from its _backsight_session argument"
		text, isErr, err = creditNoneVibe(ctx, sess, map[string]any{"verdict": "none"})
		if err != nil || !isErr || text != noCallSession {
			c.Status, c.Summary = "fail", "a call naming no session was not refused as Vibe's server refuses it: "+firstOf(err, text)
			return c
		}
		identity += ", a call naming none refused"
	}
	c.MS = int(time.Since(start).Milliseconds())
	c.Status, c.Summary = "ok", fmt.Sprintf("handshake and %d tools, %s, in %d ms", len(got), identity, c.MS)
	return c
}

// creditNoneVibe calls memory_credit with args as its arguments (verdict
// none, the session named or not): the answer's text and whether it is an
// error result.
func creditNoneVibe(ctx context.Context, sess *mcp.ClientSession, args map[string]any) (string, bool, error) {
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "memory_credit", Arguments: args})
	if err != nil {
		return "", false, err
	}
	var text string
	for _, ct := range res.Content {
		if t, ok := ct.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	return text, res.IsError, nil
}
