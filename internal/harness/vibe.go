package harness

import (
	"strings"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
)

// Vibe is Mistral Vibe's adapter (decision 0104, D1). This file is its
// shape: the type, its identity and tool names, and the contracts the
// blocks that fill it agree on. Each other part lives in one file per
// owning block, every method there a stub until its block implements it:
//
//   - vibe_install.go: home and profile recording, install, uninstall and
//     drift (block 3, https://github.com/Barben360/backsight/issues/505;
//     0104 D1 home rule, D2 delivery, D5 approvals) — detection and the
//     minimum version are THIS block's (0104 D8), already implemented there;
//   - vibe_hooks.go: hook decoding and answers, the event map (block 4,
//     https://github.com/Barben360/backsight/issues/506; 0104 D3);
//   - vibe_mcp.go: each memory call's session (block 5,
//     https://github.com/Barben360/backsight/issues/507; 0104 D4);
//   - vibe_conversations.go: the conversation store (block 6,
//     https://github.com/Barben360/backsight/issues/508; 0104 D6, D7);
//   - vibe_texts.go: skills and user-facing strings (block 7,
//     https://github.com/Barben360/backsight/issues/509; 0104 D9);
//   - vibe_doctor.go: what doctor reads beyond the installer's methods —
//     the plugin enablement and the latest root session (block 8,
//     https://github.com/Barben360/backsight/issues/510; 0104 D2, D3's
//     doctor-observable rows).
//
// A block touches this file only to add a field, never to restructure it.
//
// # On since block 6
//
// Vibe is in adapters (registry.go) since block 6 landed the conversation
// read path: the flush loop and every per-harness pass iterate it, and its
// readers answer. It is still never Default, and no command detects or
// wires it on a user's machine yet — setup, doctor and the client flags
// offer it from their own blocks (3, 8, 9) through their own code. A command
// line that names it (`backsight hook --harness vibe …`,
// `backsight mcp --harness vibe`) reaches its handlers.
//
// # Contracts
//
// Hook command line (0104 D2, D3). Vibe runs a hook handler as one shell
// string, `sh -c` in the session cwd, not a login shell (C15 §3). The
// handler for backsight's event E (an Event* id) is the shim, quoted for
// sh, followed by HookArgs(E):
//
//	"<shim>" hook --harness vibe <E>
//
// The parent `backsight hook` already reads `--harness <id>` before the
// event and hands the child the harness. The generator rule (0104's tests):
// every handler's command ends with `hook --harness vibe <event>`, the
// event its last word. The quoting is block 3's HookCommand: on Windows
// the sh form again, the shim in forward slashes, run through Git Bash
// (phase 3a ruled the form; phase 3b sets command_environment="git_bash").
//
// Memory server (0104 D2, D4, D5). The plugin's mcp.json declares the
// server named backsight (plugin.Name), stdio: command the shim, args
// MCPArgs (`mcp --harness vibe`, the server's hidden flag), and env
// MCPEnv(home): BACKSIGHT_HOME as a LITERAL written at install time with
// the value the install resolved — Vibe forwards no BACKSIGHT_HOME to a
// stdio server (it is not in the MCP SDK's inherited set, C15 §5), so a
// non-default backsight home must be written in. The literal is the home
// ROOT, never the data directory: paths.Resolve rebuilds every directory
// from it, and the data-directory form leaves the server looking for its
// config in <data>/config (block 9's chain found it unstartable). With
// the default home no literal is written: the server resolves from the
// HOME its host forwards (observed: Vibe forwards HOME, PATH and TERM,
// the SDK's inherited set). The server then asks MCPCallSession for each
// call's session (block 5): Vibe gives no _meta on stdio calls, so the
// session arrives hook-injected into the call's arguments (0104 D4), and
// the call fails closed without it.
// Vibe names the tools mcp_backsight.<tool> (the group mcp_<server>, a dot
// separator — C15 §5); whether the plugin path names the group and the
// [tools.*] approval keys the same way is block 3's to verify (0104 D5's
// conditionality).
//
// Hook events (0104 D3, ruled). The Vibe events backsight wires, their
// matchers and timeouts, and the backsight event each one runs, are the
// table in vibe_hooks.go (Events). Vibe sends its own field names; the
// ones the other harnesses do not send are in HookInput already
// (ParentSessionID, AgentName, ToolStatus; block 4 decodes them).
//
// Home and profile (0104 D1, ruled). The Vibe home is $VIBE_HOME when set
// and non-empty, else ~/.vibe, overridden by --vibe-home; it is resolved
// once, at setup or client install (ShellHome), and recorded in the
// state's per-harness entry, state.ClientFor(harnessid.Vibe).Profile
// ("" for ~/.vibe) (RecordHome); every later command reads the recorded
// one (RecordedHome), never the shell's. ProfileVar is therefore "", so
// the shared wiredProfile never reads VIBE_HOME from a shell. These are
// the HomeRecorder and HookCommander interfaces (harness.go): the code
// that needs them asserts an adapter to them, so block 3 fills only
// vibe_install.go. The vibe command runner (cli/vibe_cli.go) is this
// block's: D8's Detect is unreachable without it.
//
// Detection and minimum version (0104 D8, ruled; this block). The
// detection command is `vibe --version`, whose output is one line
// "vibe <x.y.z>" (observed: fixture model/version.txt prints
// "vibe 3.2.9"); Detect parses it, and setup and doctor refuse an older
// vibe against MinVersion (3.2.9, the version every fact of C15 was
// observed on).
type Vibe struct{}

var (
	_ Adapter       = Vibe{}
	_ HookCommander = Vibe{}
	_ HomeRecorder  = Vibe{}
)

// vibeNotYet is ErrNotImplemented for what, on one line (the sentinel is
// harness.go's, shared by every adapter's skeleton).
func vibeNotYet(what string) error { return notYetFor("vibe", what) }

// VibeServer is the memory server's name under Vibe, the key of the
// plugin's mcp.json and of its [tools.*] approval keys. Vibe names a
// server's tools mcp_<server>.<tool> (C15 §5), so the group is
// mcp_backsight and the per-tool config key backsight_<tool>.
const VibeServer = plugin.Name

// vibeToolPrefix starts every memory tool's name under Vibe:
// mcp_backsight.<tool>.
const vibeToolPrefix = "mcp_" + VibeServer + "."

func (Vibe) ID() string         { return harnessid.Vibe }
func (Vibe) Name() string       { return "Mistral Vibe" }
func (Vibe) Tag() string        { return "harness:" + harnessid.Vibe }
func (Vibe) ToolPrefix() string { return vibeToolPrefix }

// ToolNames are Claude Code's four memory tools under Vibe's prefix.
func (Vibe) ToolNames() []string {
	out := make([]string, 0, len(plugin.ToolNames))
	for _, n := range plugin.ToolNames {
		out = append(out, vibeToolPrefix+strings.TrimPrefix(n, Claude{}.ToolPrefix()))
	}
	return out
}

// HookArgs are the words after the shim in the hook handler for
// backsight's event (the hook command line contract above).
func (Vibe) HookArgs(event string) []string {
	return []string{"hook", "--harness", harnessid.Vibe, event}
}

// MCPArgs are the memory server's args in the plugin's mcp.json.
func (Vibe) MCPArgs() []string { return []string{"mcp", "--harness", harnessid.Vibe} }

// MCPEnv is the memory server's env in the plugin's mcp.json:
// BACKSIGHT_HOME as a literal, written at install time with the home root
// the install resolved ("" for the default home: no literal, and the
// server resolves from the HOME its host forwards — observed, block 9's
// chain; 0104 D2's "no forwarding" holds for BACKSIGHT_HOME itself, which
// is not in the MCP SDK's inherited set).
func (Vibe) MCPEnv(home string) map[string]string {
	if home == "" {
		return nil
	}
	return map[string]string{"BACKSIGHT_HOME": home}
}
