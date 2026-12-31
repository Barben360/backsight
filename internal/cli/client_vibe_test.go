package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// writeVibeFile writes path (its directory made) with content.
func writeVibeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// withVibeRunner replaces the vibe command with the fake answering
// `vibe --version`.
func withVibeRunner(t *testing.T, version string) {
	t.Helper()
	old := vibeRunner
	vibeRunner = fakeVibeRunner{version: version}
	t.Cleanup(func() { vibeRunner = old })
}

func installVibe(t *testing.T, args ...string) clientInstallResult {
	t.Helper()
	code, out, errOut := run(t, append([]string{"client", "install", "--vibe", "--json"}, args...)...)
	if code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	var res clientInstallResult
	jsonData(t, out, &res)
	return res
}

// client install --vibe: the shim, the plugin generated in the Vibe home,
// the four approval keys written to its config.toml, the home recorded
// with what doctor reads; Claude Code untouched.
func TestClientInstallVibeFirstTime(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	claude := withClaude(t)
	withVibeRunner(t, "3.2.9")
	res := installVibe(t)
	d := pathsOf(home)
	vibeHome := filepath.Join(home, ".vibe")
	if res.Client != harnessid.Vibe || res.Profile != vibeHome {
		t.Errorf("result %+v", res)
	}
	var names []string
	for _, s := range res.Steps {
		names = append(names, s.Name+":"+s.Status)
	}
	for _, want := range []string{"vibe:done", "shim:done", "plugin:done", "approval keys:done"} {
		if !slices.Contains(names, want) {
			t.Errorf("steps %v, want %s", names, want)
		}
	}
	if len(claude.calls) != 0 {
		t.Errorf("claude calls %v", claude.calls)
	}
	// The plugin is generated, the approval keys written.
	if raw, err := os.ReadFile(filepath.Join(vibeHome, "plugins", "backsight", "plugin.json")); err != nil || !strings.Contains(string(raw), `"name": "backsight"`) && !strings.Contains(string(raw), `"name":"backsight"`) {
		t.Errorf("plugin.json: %v %s", err, raw)
	}
	// mcp.json's env names the home ROOT the install resolved, never the
	// data directory: paths.Resolve rebuilds every directory from it, and
	// the data-directory form leaves the server looking for its config in
	// <data>/config, unstartable (block 9's chain found it so).
	var mcp struct {
		MCPServers map[string]struct {
			Env map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	raw, err := os.ReadFile(filepath.Join(vibeHome, "plugins", "backsight", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &mcp); err != nil {
		t.Fatal(err)
	}
	env := mcp.MCPServers["backsight"].Env
	if want := os.Getenv("BACKSIGHT_HOME"); env["BACKSIGHT_HOME"] != want {
		t.Errorf("mcp.json env BACKSIGHT_HOME %q, want the home root %q (data dir %q)", env["BACKSIGHT_HOME"], want, d.Data)
	}
	rawConfig, err := os.ReadFile(filepath.Join(vibeHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if missing, err := vibecfg.ApprovalKeysMissing(rawConfig); err != nil || len(missing) != 0 {
		t.Errorf("approval keys missing %v, err %v", missing, err)
	}
	// The state entry records what doctor's checks read.
	st, err := state.Load(d.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	c := st.ClientOf(harnessid.Vibe)
	if c == nil || c.PluginVersion == "" || c.ShimSHA256 == "" || c.WiredAt.IsZero() || c.Profile != "" {
		t.Errorf("recorded %+v", c)
	}
	if st.ShimTarget == "" {
		t.Error("no shim target recorded")
	}
	// The text says to restart Mistral Vibe.
	code, out, _ := run(t, "client", "install", "--vibe")
	if code != output.OK || !strings.Contains(out, "restart Mistral Vibe to load the plugin") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

// client install --vibe records a named home, and refuses what it must:
// two tool flags, a home flag without its tool, --config-dir, a missing or
// old vibe, a clashing MCP server, a moved home.
func TestClientInstallVibeRefusals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	for _, args := range [][]string{
		{"client", "install", "--vibe", "--codex"},
		{"client", "install", "--vibe-home", "/tmp/x"},
		{"client", "install", "--vibe", "--config-dir", "/tmp/y"},
	} {
		if code, _, _ := run(t, args...); code != output.Usage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
	// A missing vibe command: NeedsUser with the install action.
	vibeRunner = fakeVibeRunner{missing: true}
	code, out, _ := run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "pip install mistral-vibe") {
		t.Errorf("missing vibe: exit %d\n%s", code, out)
	}
	// An older vibe.
	withVibeRunner(t, "3.2.8")
	code, out, _ = run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "older than 3.2.9") {
		t.Errorf("old vibe: exit %d\n%s", code, out)
	}
	withVibeRunner(t, "3.2.9")
	// A user MCP server named backsight: refused, named.
	vibeHome := filepath.Join(home, ".vibe")
	if err := os.MkdirAll(vibeHome, 0o755); err != nil {
		t.Fatal(err)
	}
	writeVibeFile(t, filepath.Join(vibeHome, "config.toml"), "[[mcp_servers]]\nname = \"backsight!\"\ncommand = \"npx\"\n")
	code, out, _ = run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "backsight!") {
		t.Errorf("name clash: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(vibeHome, "config.toml")); err != nil {
		t.Fatal(err)
	}
	// A moved home: the recorded one stays wired, the new one is refused.
	other := filepath.Join(home, "other-vibe")
	if res := installVibe(t); res.Client != harnessid.Vibe {
		t.Fatalf("first install: %+v", res)
	}
	code, out, _ = run(t, "client", "install", "--vibe", "--vibe-home", other, "--json")
	if code != output.Blocked || !strings.Contains(out, "client uninstall --vibe") {
		t.Errorf("moved home: exit %d\n%s", code, out)
	}
}

// Windows (phases 3b/3c): the install is offered, but refuses before
// writing anything when no Git Bash is discoverable — backsight's hook
// commands are sh-form (phase 3a) and Vibe runs them through the shell it
// resolves, another shell when no bash.exe is found — and proceeds when
// one is.
func TestClientInstallVibeWindowsGitBash(t *testing.T) {
	defer func(old string) { clientVibeGOOS = old }(clientVibeGOOS)
	defer func(old func() string) { vibeGitBash = old }(vibeGitBash)
	clientVibeGOOS = "windows"
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.10")

	// No Git Bash discoverable: NeedsUser, naming Git Bash and the install
	// action, and nothing written — no plugin, no recorded home.
	vibeGitBash = func() string { return "" }
	code, out, _ := run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "Git Bash") || !strings.Contains(out, "winget install --id Git.Git") {
		t.Errorf("without Git Bash: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".vibe", "plugins", "backsight")); !os.IsNotExist(err) {
		t.Errorf("the refused install wrote the plugin: %v", err)
	}
	st, err := state.Load(pathsOf(home).StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if c := st.ClientOf(harnessid.Vibe); c != nil {
		t.Errorf("the refused install recorded a Vibe home: %+v", c)
	}

	// Git Bash discoverable: the install proceeds.
	vibeGitBash = func() string { return `C:\Git\bin\bash.exe` }
	if res := installVibe(t); res.Client != harnessid.Vibe {
		t.Errorf("with Git Bash: %+v", res)
	}
}

// Windows verified the binary wrapper and Git Bash hook-shell behavior on
// Vibe 3.2.10, so 3.2.9 is too old there even with Git Bash present. Unix
// keeps its 3.2.9 minimum (TestClientInstallVibeFirstTime).
func TestClientInstallVibeWindowsMinVersion(t *testing.T) {
	defer func(old string) { clientVibeGOOS = old }(clientVibeGOOS)
	defer func(old func() string) { vibeGitBash = old }(vibeGitBash)
	clientVibeGOOS = "windows"
	vibeGitBash = func() string { return `C:\Git\bin\bash.exe` }
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")

	code, out, _ := run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "Mistral Vibe 3.2.9") || !strings.Contains(out, "older than 3.2.10") {
		t.Errorf("Windows with Vibe 3.2.9: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".vibe", "plugins", "backsight")); !os.IsNotExist(err) {
		t.Errorf("the refused install wrote the plugin: %v", err)
	}

	withVibeRunner(t, "3.2.10")
	if res := installVibe(t); res.Client != harnessid.Vibe {
		t.Errorf("Windows with Vibe 3.2.10: %+v", res)
	}
}

// A plan on a Windows FIRST install, with no shim on disk (the shim step
// only plans): the plan must not error — the Windows wrapper is a copy of
// the shim binary, which does not exist yet — and must report the plugin
// step as planned, writing nothing. On a Unix host the generator is the
// Unix form and the shim is never read; on Windows this is the regression
// test for the plan reading the not-yet-installed shim binary.
func TestClientInstallVibeWindowsPlanFirstInstall(t *testing.T) {
	defer func(old string) { clientVibeGOOS = old }(clientVibeGOOS)
	defer func(old func() string) { vibeGitBash = old }(vibeGitBash)
	clientVibeGOOS = "windows"
	vibeGitBash = func() string { return `C:\Git\bin\bash.exe` }
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.10")

	code, out, errOut := run(t, "client", "install", "--vibe", "--plan", "--json")
	if code != output.OK {
		t.Fatalf("plan on a first install: exit %d\n%s%s", code, out, errOut)
	}
	var res clientInstallResult
	jsonData(t, out, &res)
	if !res.Plan {
		t.Errorf("not a plan: %+v", res)
	}
	planned := false
	for _, s := range res.Steps {
		if s.Name == "plugin" {
			planned = s.Status == "planned"
			if !planned {
				t.Errorf("plugin step status %q, want planned", s.Status)
			}
		}
	}
	if !planned {
		t.Errorf("no plugin step reported: %+v", res.Steps)
	}
	// Nothing written: no plugin, no shim.
	if _, err := os.Stat(filepath.Join(home, ".vibe", "plugins", "backsight")); !os.IsNotExist(err) {
		t.Errorf("the plan wrote the plugin: %v", err)
	}
	if _, err := os.Stat(pathsOf(home).Bin); !os.IsNotExist(err) {
		t.Errorf("the plan wrote the shim: %v", err)
	}
}

// client install --vibe --plan writes nothing: no plugin, no config.toml,
// no state entry, and says what it would do.
func TestClientInstallVibePlan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	res := installVibe(t, "--plan")
	if !res.Plan {
		t.Errorf("not a plan: %+v", res)
	}
	vibeHome := filepath.Join(home, ".vibe")
	if _, err := os.Stat(filepath.Join(vibeHome, "plugins")); !os.IsNotExist(err) {
		t.Errorf("plan wrote the plugin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vibeHome, "config.toml")); !os.IsNotExist(err) {
		t.Errorf("plan wrote config.toml: %v", err)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if c := st.ClientOf(harnessid.Vibe); c != nil && c.PluginVersion != "" {
		t.Errorf("plan recorded %+v", c)
	}
	var planned bool
	for _, s := range res.Steps {
		planned = planned || s.Status == "planned"
	}
	if !planned {
		t.Errorf("no planned step: %+v", res.Steps)
	}
}

// client install --vibe --vibe-home D records D; the default home records
// "". client uninstall --vibe removes the plugin and the approval keys and
// forgets the home; without a wiring it says so; --plan removes nothing.
func TestClientInstallVibeHomeAndUninstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	other := filepath.Join(home, "my-vibe")
	res := installVibe(t, "--vibe-home", other)
	if res.Profile != other {
		t.Errorf("profile %q, want %q", res.Profile, other)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if c := st.ClientOf(harnessid.Vibe); c == nil || c.Profile != other {
		t.Errorf("recorded %+v", c)
	}
	// Uninstall --plan removes nothing.
	code, out, _ := run(t, "client", "uninstall", "--vibe", "--plan")
	if code != output.OK || !strings.Contains(out, "planned") {
		t.Errorf("plan: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(other, "plugins", "backsight")); err != nil {
		t.Errorf("plan removed the plugin: %v", err)
	}
	// Uninstall removes the plugin, the keys, and forgets the home.
	code, out, _ = run(t, "client", "uninstall", "--vibe")
	if code != output.OK {
		t.Fatalf("uninstall: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(other, "plugins", "backsight")); !os.IsNotExist(err) {
		t.Errorf("plugin stays: %v", err)
	}
	// The config.toml held only backsight's keys: the editor removes the
	// emptied file; a file with other content stays without the keys.
	raw, err := os.ReadFile(filepath.Join(other, "config.toml"))
	if err == nil {
		if missing, err := vibecfg.ApprovalKeysMissing(raw); err != nil || len(missing) != 4 {
			t.Errorf("approval keys still there: missing %v, err %v", missing, err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	st, _ = state.Load(pathsOf(home).StateFile())
	if c := st.ClientOf(harnessid.Vibe); c != nil && c.PluginVersion != "" {
		t.Errorf("home not forgotten: %+v", c)
	}
	if !strings.Contains(out, "restart Mistral Vibe") {
		t.Errorf("no restart hint:\n%s", out)
	}
	// Unwired: the command says so and does nothing.
	code, out, _ = run(t, "client", "uninstall", "--vibe")
	if code != output.OK || !strings.Contains(out, "not wired") {
		t.Errorf("unwired: exit %d\n%s", code, out)
	}
}

// The flag refusals of client uninstall --vibe.
func TestClientUninstallVibeRefusals(t *testing.T) {
	devInstall(t, true)
	withClaude(t)
	for _, args := range [][]string{
		{"client", "uninstall", "--vibe", "--codex"},
		{"client", "uninstall", "--vibe-home", "/tmp/x"},
		{"client", "uninstall", "--vibe", "--config-dir", "/tmp/y"},
		{"client", "uninstall"},
	} {
		if code, _, _ := run(t, args...); code != output.Usage {
			t.Errorf("%v: exit %d, want usage", args, code)
		}
	}
}

// The install then uninstall gives the config back: the approval keys gone,
// the rest of config.toml byte for byte.
func TestVibeInstallThenUninstallGivesConfigBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	vibeHome := filepath.Join(home, ".vibe")
	if err := os.MkdirAll(vibeHome, 0o755); err != nil {
		t.Fatal(err)
	}
	writeVibeFile(t, filepath.Join(vibeHome, "config.toml"), "active_model = \"x\"\n\n[ui]\ntheme = \"dark\"\n")
	before, _ := os.ReadFile(filepath.Join(vibeHome, "config.toml"))
	installVibe(t)
	code, out, _ := run(t, "client", "uninstall", "--vibe")
	if code != output.OK {
		t.Fatalf("uninstall: exit %d\n%s", code, out)
	}
	after, _ := os.ReadFile(filepath.Join(vibeHome, "config.toml"))
	if string(after) != string(before) {
		t.Errorf("config.toml not given back:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
