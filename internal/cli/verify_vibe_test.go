package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
)

// wireVibeRecord records Mistral Vibe as wired (what client install --vibe
// writes).
func wireVibeRecord(t *testing.T, home string) {
	t.Helper()
	if err := state.Update(pathsOf(home), "test", func(s *state.State) error {
		s.ClientFor(harnessid.Vibe).PluginVersion = "3.2.9+abc"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// vibeHookArgs are the backsight events of Vibe's hooks, once each.
func vibeHookArgs() []string {
	var out []string
	for _, e := range vibe.Events() {
		if !slices.Contains(out, e.Event) {
			out = append(out, e.Event)
		}
	}
	return out
}

// verify --vibe runs each of Mistral Vibe's hooks through the real
// supervisor and the real memory server in Vibe's mode, its calls naming
// their session in the _backsight_session argument, then the round trip;
// Claude Code's own hooks are not among them.
func TestVerifyVibeRunsVibesHooksItsServerAndARoundTrip(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	wireVibeRecord(t, home)
	asShim(t)
	fastVerify(t)
	documentUnits[verifyDoc] = 2
	recallAnswer = `[{"id":"m1","text":"The user chose a verification codeword.","type":"world","scores":{"reranker":0.9}}]`
	appendConfig(t, home, "[recall]\nfailure_pitfalls = true")

	code, out, errOut := run(t, "verify", "--vibe", "--json")
	if code != output.OK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	checks := parseVerify(t, out)
	for _, arg := range vibeHookArgs() {
		if c := checks["hook "+arg]; c.Status != "ok" {
			t.Errorf("hook %s: %+v", arg, c)
		}
	}
	if len(vibeHookArgs()) != 9 {
		t.Errorf("Vibe's hooks %v", vibeHookArgs())
	}
	if c := checks["hook pre-tool-use question"]; c.Status != "ok" {
		t.Errorf("the question-gate row: %+v", c)
	}
	if c := checks["mcp"]; c.Status != "ok" || !strings.Contains(c.Summary, "and 4 tools") || !strings.Contains(c.Summary, "session read from its _backsight_session argument") || !strings.Contains(c.Summary, "a call naming none refused") {
		t.Errorf("mcp: %+v", c)
	}
	if checks["round_trip"].Status != "ok" || retained.Load() != 1 {
		t.Errorf("round trip: %+v", checks["round_trip"])
	}
	var env struct {
		Data verifyResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if env.Data.Client != "vibe" {
		t.Errorf("client %q", env.Data.Client)
	}
	if left, _ := filepath.Glob(filepath.Join(pathsOf(home).SessionsDir(), "backsight-verify*")); len(left) > 0 {
		t.Errorf("synthetic session state left behind: %v", left)
	}
	if left, _ := filepath.Glob(filepath.Join(pathsOf(home).SessionsDir(), "child-backsight-verify*")); len(left) > 0 {
		t.Errorf("synthetic child session state left behind: %v", left)
	}
	// Claude Code's verify is as it was: its hooks, no client named.
	code, out, _ = run(t, "verify", "--no-round-trip", "--json")
	if c := parseVerify(t, out); code != output.OK || c["hook post-tool-use-failure"].Status != "ok" || strings.Contains(out, `"client"`) {
		t.Errorf("Claude Code's verify: exit %d %s", code, out)
	}
}

// The shim runs as Vibe runs it: `hook --harness vibe <event>` with a
// Vibe-shaped event on stdin, and `mcp --harness vibe`.
func TestVerifyVibeRunsTheShimAsVibe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a sh script stands for the shim")
	}
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	wireVibeRecord(t, home)
	logDir := t.TempDir()
	shim := filepath.Join(t.TempDir(), "backsight")
	// The server's run ends at once: no handshake, nothing waited for.
	script := "#!/bin/sh\nn=$(ls " + logDir + " | wc -l)\necho \"$*\" > " + logDir + "/$n.args\n[ \"$1\" = mcp ] && exit 0\ncat > " + logDir + "/$n.in\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	withShim(t, shim)
	code, out, _ := run(t, "verify", "--vibe", "--no-round-trip", "--json")
	checks := parseVerify(t, out)
	if code != output.Blocked || checks["mcp"].Status != "fail" || checks["hook stop"].Status != "ok" {
		t.Fatalf("exit %d %s", code, out)
	}
	ins := map[string]map[string]any{}
	var preTool []map[string]any // the pre-tool-use handler runs twice: two rows
	var mcpRan bool
	files, _ := filepath.Glob(filepath.Join(logDir, "*.args"))
	for _, f := range files {
		args, _ := os.ReadFile(f)
		words := strings.Fields(string(args))
		if strings.Join(words, " ") == "mcp --harness vibe" {
			mcpRan = true
			continue
		}
		if len(words) != 4 || words[0] != "hook" || words[1] != "--harness" || words[2] != "vibe" {
			t.Errorf("shim run as %q", args)
			continue
		}
		raw, _ := os.ReadFile(strings.TrimSuffix(f, ".args") + ".in")
		var in map[string]any
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Errorf("%s: %v %s", words[3], err, raw)
		}
		ins[words[3]] = in
		if words[3] == "pre-tool-use" {
			preTool = append(preTool, in)
		}
	}
	if !mcpRan {
		t.Error("the server was not started as mcp --harness vibe")
	}
	if len(files) != len(vibeHookArgs())+2 {
		t.Errorf("shim runs %d, want %d (each hook event once, the pre-tool-use handler twice — its two rows — then the server)", len(files), len(vibeHookArgs())+2)
	}
	if len(ins) != len(vibeHookArgs()) {
		t.Errorf("hooks run %d, want %d", len(ins), len(vibeHookArgs()))
	}
	// The two pre-tool-use runs carry the two rows' payloads: the question
	// gate's (Vibe's question tool) and the identity row's (a memory tool).
	if len(preTool) != 2 {
		t.Fatalf("pre-tool-use ran %d times, want 2 (the question-gate row and the identity row)", len(preTool))
	}
	names := map[string]bool{}
	for _, in := range preTool {
		names[in["tool_name"].(string)] = true
	}
	if !names[vibe.QuestionTool()] || !names["mcp_backsight.memory_search"] {
		t.Errorf("pre-tool-use payloads %v, want the question tool and a memory tool", names)
	}
	if in := ins["user-prompt-submit"]; in["turn_id"] == nil || in["input_kind"] != "user" || in["hook_event_name"] != "pre_agent" {
		t.Errorf("UserPromptSubmit %v", in)
	}
	if in := ins["pre-tool-use"]; in["tool_name"] != "mcp_backsight.memory_search" || in["tool_call_id"] == nil {
		t.Errorf("PreToolUse %v", in)
	}
	post := ins["post-tool-use"]
	if post["tool_name"] != "mcp_backsight.memory_search" || post["tool_status"] != "success" || post["tool_output_text"] == nil {
		t.Errorf("PostToolUse %v", post)
	}
	if in := ins["session-start"]; in["source"] != "startup" || in["agent_name"] != "default" {
		t.Errorf("SessionStart %v", in)
	}
	// A subagent row's payload names its parent and a child- session id.
	for _, ev := range []string{"subagent-start", "subagent-stop"} {
		in := ins[ev]
		if in == nil {
			t.Errorf("%s not run", ev)
			continue
		}
		if in["parent_session_id"] == nil || !strings.HasPrefix(in["session_id"].(string), "child-") {
			t.Errorf("%s %v", ev, in)
		}
	}
	if in := ins["post-tool-use-failure"]; in["tool_status"] != "failure" {
		t.Errorf("PostToolUseFailure %v", in)
	}
}

// A server that does not read each call's session from its
// _backsight_session argument (the shim starting Claude Code's server)
// fails the check.
func TestVerifyVibeFailsAServerBlindToTheArgument(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a sh script stands for the shim")
	}
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	wireVibeRecord(t, home)
	asShim(t)
	exe, _ := os.Executable()
	shim := filepath.Join(t.TempDir(), "backsight")
	script := "#!/bin/sh\nif [ \"$1\" = mcp ]; then exec '" + exe + "' mcp; fi\nexec '" + exe + "' \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	withShim(t, shim)
	code, out, _ := run(t, "verify", "--vibe", "--no-round-trip", "--json")
	c := parseVerify(t, out)["mcp"]
	if code != output.Blocked || c.Status != "fail" || !strings.Contains(c.Summary, "_backsight_session") {
		t.Errorf("exit %d %+v", code, c)
	}
}

// A pre_tool answer without the identity injection fails the check: the
// shim running the supervisor in Claude Code's mode, which injects
// nothing (0104 D4 is Vibe's own contract).
func TestVerifyVibeFailsAHookBlindToTheInjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a sh script stands for the shim")
	}
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	wireVibeRecord(t, home)
	asShim(t)
	exe, _ := os.Executable()
	shim := filepath.Join(t.TempDir(), "backsight")
	// hook --harness vibe <event> becomes hook <event>; the server stays
	// in Vibe's mode, so only the hook rows change.
	script := "#!/bin/sh\nif [ \"$1\" = hook ] && [ \"$2\" = --harness ]; then shift 3; set -- hook \"$@\"; fi\nexec '" + exe + "' \"$@\"\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	withShim(t, shim)
	code, out, _ := run(t, "verify", "--vibe", "--no-round-trip", "--json")
	c := parseVerify(t, out)["hook pre-tool-use"]
	if code != output.Blocked || c.Status != "fail" || !strings.Contains(c.Summary, "_backsight_session") {
		t.Errorf("exit %d %+v", code, c)
	}
	if m := parseVerify(t, out)["mcp"]; m.Status != "ok" {
		t.Errorf("the server was left in Vibe's mode: %+v", m)
	}
}

// The pre_tool answer inspector: the injection naming the payload's
// session, every other argument preserved; anything else refused.
func TestVibePreToolAnswer(t *testing.T) {
	sid := "backsight-verify-session-1"
	check := vibePreToolAnswer(sid)
	right := `{"hook_specific_output":{"tool_input":{"query":"verify","_backsight_session":"` + sid + `"}}}`
	if why := check([]byte(right)); why != "" {
		t.Errorf("the right answer refused: %s", why)
	}
	for name, raw := range map[string]string{
		"empty":             "",
		"not json":          "nope",
		"no injection":      `{"hook_specific_output":{"tool_input":{"query":"verify"}}}`,
		"another session":   `{"hook_specific_output":{"tool_input":{"query":"verify","_backsight_session":"other"}}}`,
		"arguments altered": `{"hook_specific_output":{"tool_input":{"_backsight_session":"` + sid + `"}}}`,
		"no tool_input":     `{"hook_specific_output":{"additional_context":"ctx"}}`,
	} {
		if why := check([]byte(raw)); why == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Broken hooks and server fail, named; with feedback off the server has no
// memory_credit and the session is not checked, which is no failure.
func TestVerifyVibeCatchesBrokenHooksAndFeedbackOff(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	wireVibeRecord(t, home)
	if _, err := os.Stat("/bin/false"); err != nil {
		t.Skip("/bin/false missing")
	}
	withShim(t, "/bin/false")
	code, out, _ := run(t, "verify", "--vibe", "--no-round-trip", "--json")
	checks := parseVerify(t, out)
	if code != output.Blocked || checks["hook session-start"].Status != "fail" || !strings.Contains(checks["hook session-start"].Summary, "exit:") || checks["mcp"].Status != "fail" {
		t.Errorf("exit %d %s", code, out)
	}
	asShim(t)
	appendConfig(t, home, "[feedback]\nenabled = false")
	code, out, _ = run(t, "verify", "--vibe", "--no-round-trip", "--json")
	if c := parseVerify(t, out)["mcp"]; code != output.OK || c.Status != "ok" || !strings.Contains(c.Summary, "and 3 tools") || !strings.Contains(c.Summary, "not checked") {
		t.Errorf("feedback off: exit %d %+v", code, c)
	}
}

// verify --vibe needs Mistral Vibe wired; it takes neither --live nor
// Claude Code's --config-dir, and not --codex at the same time.
func TestVerifyVibeRefusals(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	asShim(t)
	code, out, _ := run(t, "verify", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "backsight client install --vibe") {
		t.Errorf("not wired: exit %d %s", code, out)
	}
	wireVibeRecord(t, home)
	if code, out, _ := run(t, "verify", "--vibe", "--live", "--json"); code != output.Usage || !strings.Contains(out, "drop --vibe") {
		t.Errorf("--live: exit %d %s", code, out)
	}
	if code, _, _ := run(t, "verify", "--vibe", "--config-dir", home); code != output.Usage {
		t.Errorf("--config-dir: exit %d", code)
	}
	if code, out, _ := run(t, "verify", "--vibe", "--codex", "--json"); code != output.Usage || !strings.Contains(out, "once for each") {
		t.Errorf("--codex with --vibe: exit %d %s", code, out)
	}
}

// The synthetic events are the shapes Vibe 3.2.9 sends (the recorded
// hooks/*.json): DecodeHook reads each one back.
func TestVibeSyntheticInputDecodes(t *testing.T) {
	dir := t.TempDir()
	seen := map[string]bool{}
	for _, e := range vibe.Events() {
		if seen[e.Event] {
			continue
		}
		seen[e.Event] = true
		raw := vibeSyntheticInput(e, "backsight-verify-abc123", "turn-1", dir)
		in, err := (harness.Vibe{}).DecodeHook(e.Event, raw)
		if err != nil {
			t.Errorf("%s: %v", e.Event, err)
			continue
		}
		if in.SessionID == "" || in.Cwd != dir {
			t.Errorf("%s: %+v", e.Event, in)
		}
		switch e.Event {
		case harness.EventSubagentStart, harness.EventSubagentStop:
			if in.ParentSessionID != "backsight-verify-abc123" || !strings.HasPrefix(in.SessionID, "child-") {
				t.Errorf("%s: parent %q session %q", e.Event, in.ParentSessionID, in.SessionID)
			}
		case harness.EventPostToolUseFailure:
			if in.ToolStatus != "failure" {
				t.Errorf("%s: status %q", e.Event, in.ToolStatus)
			}
		}
	}
}
