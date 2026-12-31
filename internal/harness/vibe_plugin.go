package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Barben360/backsight/internal/plugin"
)

// Vibe's generated plugin (block 3, https://github.com/Barben360/backsight/issues/505;
// 0104 D2): one native plugin, <vibe home>/plugins/backsight/, holding the
// manifest (plugin.json), the memory server (mcp.json), the hooks
// (ai.mistral.vibe/hooks.toml), the skills (skills/) and a small wrapper
// (backsight-shim) that mcp.json's command runs.
//
// Vibe has no plugin command: install, update and uninstall are file
// copies, and Vibe discovers the plugin by scanning <home>/plugins/.
// Sessions pin the plugin set by content digest, so an update takes effect
// on new sessions (0104 D2); the pinned copies are read-only.
//
// The wrapper exists because mcp.json's command cannot be an absolute path
// (Vibe refuses one — "stdio command must be a bare executable or start
// with './'" — and a ./ path must resolve inside the plugin root, verified
// in block 3, fixtures internal/testdata/vibe/3.2.9/plugin-path/): the
// wrapper lives inside the plugin root and execs the shim, so the server
// does not depend on the launching environment's PATH. Its exec bit
// survives the session's pinning copy (verified there).
//
// The Windows form (0104 D2, ruled in phase 3a): Vibe spawns the MCP stdio
// command directly with CreateProcess (verified in Vibe 3.2.10's
// _mcp_command.py, independent of any shell), which cannot start an sh
// script, so the wrapper is a copy of the shim binary itself, named
// current.exe inside the plugin root. Hook commands keep the sh form,
// run through Git Bash, which Vibe 3.2.10 auto-detects when a bash.exe is
// discoverable (host_command_environment_mode, phase 3b), with the shim
// path in forward slashes.

const (
	// VibePlugin is the generated plugin's name and directory name.
	VibePlugin = plugin.Name // "backsight"
	// vibeLayout changes whenever the generated tree changes shape, so a
	// development build gets a new plugin version.
	vibeLayout = "1"
)

// vibeWrapperName is the wrapper inside the plugin root; mcp.json's
// command is "./" + vibeWrapperName(). On Unix it is the sh script
// "backsight-shim" (vibeWrapperScript), which execs the shim. On Windows
// it is a copy of the shim binary itself (vibeTree), under the shim's own
// exec-form name (plugin.ShimName: current.exe) — CreateProcess runs a
// binary, not a script.
func vibeWrapperName() string {
	if vibeGOOS == "windows" {
		return plugin.ShimName(vibeGOOS)
	}
	return "backsight-shim"
}

// vibeGOOS is the system the plugin is generated for; tests replace it.
var vibeGOOS = runtime.GOOS

// VibePluginDir is where the plugin is installed under a Vibe home.
func VibePluginDir(vibeHome string) string {
	return filepath.Join(vibeHome, "plugins", VibePlugin)
}

// VibeVersion is the plugin's version for binary and shim: the binary's,
// plus a hash of what the generated files depend on (the shim, the
// layout), as Codex's plugin version is made.
func VibeVersion(binary, shim string) string {
	h := shortHash(vibeLayout, shim)
	switch {
	case binary == "" || binary == "dev":
		return "0.0.0-dev+" + h
	case strings.Contains(binary, "+"):
		return binary + "." + h
	}
	return binary + "+" + h
}

// vibeManifest is plugin.json: the Agent Plugins 1.0 manifest with the
// ai.mistral.vibe extension (0104 D2), every field one the strict schema
// defines. defaultEnabled turns the plugin on without an enabled_plugins
// edit.
func vibeManifest(version string) map[string]any {
	return map[string]any{
		"$schema":     "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":        VibePlugin,
		"version":     version,
		"description": "Long-term memory for Mistral Vibe on your own Hindsight server: the memory tools, hooks and skills",
		"author":      map[string]string{"name": plugin.Name},
		"extensions": map[string]any{
			"ai.mistral.vibe": map[string]any{
				"schemaVersion":  1,
				"displayName":    "backsight",
				"defaultEnabled": true,
			},
		},
	}
}

// vibeMCPJSON is mcp.json: the memory server, stdio, named backsight
// (VibeServer), the wrapper as command (an absolute path is refused),
// MCPArgs as args, and MCPEnv(home) as env — BACKSIGHT_HOME a literal
// written at install time with the home root (0104 D2), omitted for the
// default home (the server resolves from the HOME its host forwards).
// The server's cwd defaults to the plugin root.
func vibeMCPJSON(home string) map[string]any {
	srv := map[string]any{
		"type":    "stdio",
		"command": "./" + vibeWrapperName(),
		"args":    Vibe{}.MCPArgs(),
	}
	if env := (Vibe{}).MCPEnv(home); len(env) > 0 {
		srv["env"] = env
	}
	return map[string]any{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
		"mcpServers": map[string]any{
			VibeServer: srv,
		},
	}
}

// vibeWrapperScript is the Unix wrapper mcp.json runs: exec the shim with
// the args mcp.json gives, so the server is whatever the shim currently
// points to, whatever the launching environment's PATH holds. Windows has
// no script wrapper: its wrapper is a copy of the shim binary (vibeTree).
func vibeWrapperScript(shim string) []byte {
	return []byte("#!/bin/sh\nexec " + QuoteSh(shim) + " \"$@\"\n")
}

// tomlBasic quotes s as a TOML basic string: the strict hooks schema reads
// basic or literal strings, and backsight's own words need only these
// escapes.
func tomlBasic(s string) string {
	r := strings.NewReplacer(
		`\`, `\\`, `"`, `\"`,
		"\n", `\n`, "\r", `\r`, "\t", `\t`,
	)
	return `"` + r.Replace(s) + `"`
}

// vibeHooksTOML is ai.mistral.vibe/hooks.toml: one [[hooks]] entry per row
// of Events(), in order, written with only the fields the strict schema
// defines (name, type, command, match, timeout). Names are unique — Vibe
// reports a duplicate and skips the hook. Every handler's command ends
// with hook --harness vibe <event> (0104's generator rule), the matcher is
// the ruled TOML string, and the timeout is seconds written as a float
// (the schema types it float; Vibe's default, 60 s, is never left).
//
// The row filters the strict schema cannot express — VibeEvent's
// ParentSession and ToolStatus guards — are not written here: the rows
// they guard fire on every matching turn and the HANDLER filters on the
// payload (block 4 designed the split, block 10 enforced it in the
// handlers), so the two post_tool rows on mcp_backsight.* and the
// "*" subagent rows are distinguished only by their command's last word.
// The commands take HookCommand's windows form when generating for
// Windows (vibeGOOS): the sh form again, the shim in forward slashes, run
// through Git Bash.
func vibeHooksTOML(shim string) ([]byte, error) {
	c := Vibe{}
	windows := vibeGOOS == "windows"
	var b strings.Builder
	for i, e := range c.Events() {
		cmd, err := c.HookCommand(shim, e.Event, windows)
		if err != nil {
			return nil, err
		}
		b.WriteString("[[hooks]]\n")
		b.WriteString("name = " + tomlBasic(fmt.Sprintf("backsight-%d-%s", i+1, e.Event)) + "\n")
		b.WriteString("type = " + tomlBasic(e.Name) + "\n")
		b.WriteString("command = " + tomlBasic(cmd) + "\n")
		if e.Matcher != "" {
			b.WriteString("match = " + tomlBasic(e.Matcher) + "\n")
		}
		b.WriteString("timeout = " + strconv.FormatFloat(float64(e.Timeout), 'f', 1, 64) + "\n\n")
	}
	return []byte(b.String()), nil
}

// vibeTree is the generated plugin for shim, binary and home, by path
// relative to the plugin's root, slash-separated: the manifest, mcp.json,
// the wrapper, the hooks and the skills. home is the BACKSIGHT_HOME value
// the install resolved ("" for the default home), written into mcp.json's
// env (vibeMCPJSON).
//
// The form is vibeGOOS's. On Unix the wrapper is the sh script
// vibeWrapperScript. On Windows the wrapper is a copy of the shim binary
// itself, named current.exe inside the plugin root: Vibe spawns the MCP
// stdio command with CreateProcess, which cannot start an sh script, and
// a ./ command must resolve inside the plugin root. shimBin is that
// binary, read by the caller (vibeTreeRead); it is ignored on Unix, and
// the Windows form refuses to generate without it rather than write an
// empty wrapper no check would flag. allowMissingShim is true only for a
// first install's plan (vibeTreeRead derives it from plan and the existing
// tree): the shim step has not put the binary on disk yet, a plan writes
// nothing, and with no existing tree to compare the wrapper's bytes cannot
// change what the plan reports.
func vibeTree(shim string, shimBin []byte, binary, home string, skills map[string][]byte, allowMissingShim bool) (map[string][]byte, error) {
	windows := vibeGOOS == "windows"
	hooks, err := vibeHooksTOML(shim)
	if err != nil {
		return nil, err
	}
	manifest, err := marshalDoc(vibeManifest(VibeVersion(binary, shim)))
	if err != nil {
		return nil, err
	}
	mcp, err := marshalDoc(vibeMCPJSON(home))
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{
		"plugin.json":                manifest,
		"mcp.json":                   mcp,
		"ai.mistral.vibe/hooks.toml": hooks,
	}
	if windows {
		if len(shimBin) == 0 && !allowMissingShim {
			return nil, errors.New("the Windows wrapper is a copy of the shim binary (current.exe): no shim binary given")
		}
		out[vibeWrapperName()] = shimBin
	} else {
		out[vibeWrapperName()] = vibeWrapperScript(shim)
	}
	for p, raw := range skills {
		out[p] = raw
	}
	return out, nil
}

// vibeShimBin is the shim's binary for the Windows form, whose wrapper is
// a copy of it: nil on Unix, whose wrapper is the sh script
// vibeWrapperScript and never reads the shim. allowMissingShim is true only
// for a first install's plan: the shim step of the same run installs the
// binary after this plan, a plan writes nothing, and with no existing tree
// there is nothing to compare the wrapper's bytes against. A missing shim
// in every other case, and any other read error, fails.
func vibeShimBin(shim string, allowMissingShim bool) ([]byte, error) {
	if vibeGOOS != "windows" {
		return nil, nil
	}
	raw, err := os.ReadFile(shim)
	if err != nil {
		if allowMissingShim && errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("the Windows wrapper is a copy of the shim binary: %w", err)
	}
	return raw, nil
}

// vibeTreeRead is vibeTree with the shim's binary read for the Windows
// form (vibeShimBin); on Unix it reads nothing and generates the script
// wrapper. Install and Drift both generate through it, so the tree they
// compare and write always carries the wrapper's bytes. Only plan with no
// existing tree is a first-install plan, the sole case that may generate
// without the shim binary; Drift passes plan false.
func vibeTreeRead(shim, binary, home string, skills map[string][]byte, plan, treeExists bool) (map[string][]byte, error) {
	allowMissingShim := plan && !treeExists
	shimBin, err := vibeShimBin(shim, allowMissingShim)
	if err != nil {
		return nil, err
	}
	return vibeTree(shim, shimBin, binary, home, skills, allowMissingShim)
}

// vibeReadTree is the files under the plugin's directory (none when it is
// missing): the whole directory is backsight's, unlike Codex's
// marketplace, which shares its root with other plugins.
func vibeReadTree(dir string) (map[string][]byte, error) {
	have := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		have[filepath.ToSlash(rel)] = raw
		return nil
	})
	if err != nil {
		return nil, err
	}
	return have, nil
}

// vibeChanged reports whether two generated trees differ (a path added,
// removed or changed).
func vibeChanged(have, want map[string][]byte) bool {
	for p, v := range want {
		if w, ok := have[p]; !ok || !bytes.Equal(v, w) {
			return true
		}
	}
	for p := range have {
		if _, ok := want[p]; !ok {
			return true
		}
	}
	return false
}

// vibeOurs reports that the plugin directory holds backsight's generated
// plugin: its manifest names backsight, by backsight, with the
// ai.mistral.vibe extension. Anything else there is the user's, and is
// never overwritten or removed.
func vibeOurs(dir string) bool {
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return false
	}
	var m struct {
		Name       string                     `json:"name"`
		Author     struct{ Name string }      `json:"author"`
		Extensions map[string]json.RawMessage `json:"extensions"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	_, ext := m.Extensions["ai.mistral.vibe"]
	return m.Name == VibePlugin && m.Author.Name == plugin.Name && ext
}
