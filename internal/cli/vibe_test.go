package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/session"
)

// The hook command line of the Vibe contract selects Vibe and its event
// through `backsight hook`'s own parsing, and the memory server takes the
// contract's --harness.
func TestVibeCommandLinesReachVibe(t *testing.T) {
	v := harness.Vibe{}
	for _, e := range v.Events() {
		args := v.HookArgs(e.Event)
		if args[0] != "hook" {
			t.Fatalf("%v does not start with hook", args)
		}
		a, event, ok := hookArgs(args[1:])
		if !ok || reflect.TypeOf(a) != reflect.TypeOf(v) || event != e.Event {
			t.Errorf("%v: adapter %T, event %q, ok %v", args, a, event, ok)
		}
	}
	mcpArgs := v.MCPArgs()
	cmd := newMCPCmd()
	if mcpArgs[0] != "mcp" || cmd.ParseFlags(mcpArgs[1:]) != nil || cmd.Flags().Lookup("harness").Value.String() != harnessid.Vibe {
		t.Errorf("mcp %v: --harness %q", mcpArgs, cmd.Flags().Lookup("harness").Value.String())
	}
}

// A Vibe hook, through the real supervisor and child, reads a recorded
// Vibe payload and answers in Vibe's shapes (block 4): the session-start
// guide as hook_specific_output.additional_context and the banner as
// system_message, with the live session recorded under the payload's id
// (PairsBySession: no pid reaches a Vibe hook's environment). The same
// payload to Claude Code's hook is answered in Claude Code's shapes.
func TestAVibeHookAnswersInVibesShapes(t *testing.T) {
	home := hookHome(t)
	childFromTestBinary(t, "")
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "testdata", "vibe", "3.2.9", "hooks", "session_start.startup.json"))
	if err != nil {
		t.Fatal(err)
	}
	args := harness.Vibe{}.HookArgs(harness.EventSessionStart)
	code, out := runHookCmd(t, string(raw), args[1:]...)
	if code != 0 {
		t.Fatalf("exit %d, printed %q", code, out)
	}
	var answer struct {
		SystemMessage string `json:"system_message"`
		Specific      struct {
			Context string `json:"additional_context"`
		} `json:"hook_specific_output"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		t.Fatalf("invalid JSON: %s", out)
	}
	if answer.Specific.Context == "" || answer.SystemMessage == "" {
		t.Errorf("answer %q: no additional_context or system_message", out)
	}
	// The payload's session id is the recorded run's; the hook records it
	// under that id.
	if _, ok := session.ReadLiveSession(pathsOf(home).SessionsDir(), "bcd64888-1c5b-4b27-ad73-82d228501201"); !ok {
		t.Error("a Vibe hook recorded no session")
	}
	// The same input as Claude Code's is answered in Claude Code's shapes.
	if code, out := runHookCmd(t, string(raw), harness.EventSessionStart); code != 0 || !strings.Contains(out, "hookSpecificOutput") {
		t.Errorf("Claude Code's hook: exit %d, printed %q", code, out)
	}
}

// The vibe runner is wired for the adapter's id, so Detect's command line
// reaches the vibe binary (tests replace the runner).
func TestVibeRunnerIsWired(t *testing.T) {
	if toolRunner(harnessid.Vibe) == nil {
		t.Error("no runner for vibe")
	}
	if toolRunner("no-such-tool") != nil {
		t.Error("a runner for an unknown tool")
	}
}
