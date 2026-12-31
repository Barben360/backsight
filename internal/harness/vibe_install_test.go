package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// Block 3 owns vibe_install.go whole (0104 D1, D2, D5, D8): every method
// implemented here, with its tests below.
func init() {
	vibeOwns("vibe_install.go", vibePart{over: true,
		done: []string{"MinVersion", "MinVersionFor", "ProfileVar", "IsDefaultProfile", "Locate", "Detect", "Install", "Uninstall",
			"Installed", "Drift", "HookCommand", "ShellHome", "RecordHome", "RecordedHome"}})
}

// vibeIntegration is the Integration a Vibe install generates from: the
// data directory, the stable shim, the binary's version, and the home root
// the BACKSIGHT_HOME value names (the data directory's parent in these
// tests, as paths.Resolve lays a BACKSIGHT_HOME home out).
func vibeIntegration(data, binary string) Integration {
	return Integration{Data: data, Home: filepath.Dir(data), Shim: filepath.Join(data, "bin", "current"), BinaryVersion: binary}
}

// Install: the plugin the first time (plan writes nothing), nothing the
// second, the tree again for a new binary or a moved shim; a foreign
// plugin directory is a conflict, never overwritten.
func TestVibeInstall(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows form has TestVibeInstallWindowsForm
	home := t.TempDir()
	data := filepath.Join(home, "data")
	env := Env{Home: home}
	v := Vibe{}
	dir := VibePluginDir(filepath.Join(home, ".vibe"))
	in := vibeIntegration(data, "1.0.0")

	// Plan: the step is reported, nothing is written.
	res, err := v.Install(context.Background(), env, in, true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStep(res, "plugin") || res.Version != VibeVersion("1.0.0", in.Shim) {
		t.Errorf("plan: %+v", res)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("plan wrote the plugin: %v", err)
	}

	// The first install writes the tree, wrapper executable.
	res, err = v.Install(context.Background(), env, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStep(res, "plugin") {
		t.Errorf("first install: %+v", res)
	}
	for _, p := range []string{"plugin.json", "mcp.json", vibeWrapperName(), filepath.Join("ai.mistral.vibe", "hooks.toml")} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("the tree is not written: %s: %v", p, err)
		}
	}
	// The exec bit is a Unix filesystem property; Windows enforces none.
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, vibeWrapperName())); err != nil || fi.Mode()&0o100 == 0 {
			t.Errorf("the wrapper is not executable: %v %v", fi, err)
		}
	}
	if n := len(v.Skills(in.Shim)); n == 0 {
		t.Error("no skills generated")
	} else if _, err := os.Stat(filepath.Join(dir, "skills")); err != nil {
		t.Errorf("the skills are not written: %v", err)
	}

	// The second install changes nothing.
	res, err = v.Install(context.Background(), env, in, false)
	if err != nil || hasStep(res, "plugin") {
		t.Errorf("second install: %+v %v", res, err)
	}

	// A new binary: the tree is written again (the version moved).
	if _, err := v.Install(context.Background(), env, vibeIntegration(data, "1.1.0"), false); err != nil {
		t.Fatal(err)
	}
	res, err = v.Install(context.Background(), env, vibeIntegration(data, "1.1.0"), false)
	if err != nil || hasStep(res, "plugin") {
		t.Errorf("same binary again: %+v %v", res, err)
	}

	// A foreign plugin directory is a conflict, and stays.
	foreign := filepath.Join(home, "foreign")
	envF := Env{Home: home, Profile: foreign}
	fdir := VibePluginDir(foreign)
	if err := os.MkdirAll(fdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fdir, "plugin.json"), []byte(`{"name":"backsight","author":{"name":"someone-else"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Install(context.Background(), envF, in, false); err == nil || !strings.Contains(err.Error(), "did not generate") {
		t.Errorf("a foreign plugin: %v", err)
	} else if !errorsAsInstallError(err, Conflict) {
		t.Errorf("a foreign plugin is not a Conflict: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(fdir, "plugin.json")); !strings.Contains(string(raw), "someone-else") {
		t.Error("the foreign plugin was overwritten")
	}
	// A directory with files but no manifest of ours is foreign too.
	if err := os.Remove(filepath.Join(fdir, "plugin.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fdir, "notes.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Install(context.Background(), envF, in, false); err == nil {
		t.Error("a foreign directory without a manifest accepted")
	}
	if raw, _ := os.ReadFile(filepath.Join(fdir, "notes.txt")); string(raw) != "mine" {
		t.Error("the foreign directory was overwritten")
	}

	// A file inside backsight's own directory that this generation did
	// not produce is refused and named, never deleted. The tree on disk
	// is 1.1.0's at this point.
	in111 := vibeIntegration(data, "1.1.0")
	extra := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(extra, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Install(context.Background(), env, in111, false); err == nil || !strings.Contains(err.Error(), "notes.txt") {
		t.Errorf("an extra file: %v", err)
	} else if !errorsAsInstallError(err, Conflict) {
		t.Errorf("an extra file is not a Conflict: %v", err)
	}
	if raw, _ := os.ReadFile(extra); string(raw) != "mine" {
		t.Error("the extra file was deleted")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	// A lost exec bit with unchanged contents is repaired by a re-install,
	// and the step says it changed something. Exec bits are a Unix filesystem
	// property; Windows enforces none, so there is nothing to repair there.
	if runtime.GOOS != "windows" {
		wrapper := filepath.Join(dir, vibeWrapperName())
		if err := os.Chmod(wrapper, 0o644); err != nil {
			t.Fatal(err)
		}
		res, err = v.Install(context.Background(), env, in111, false)
		if err != nil || !hasStep(res, "plugin") {
			t.Errorf("bit repair: %+v %v", res, err)
		}
		if fi, _ := os.Stat(wrapper); fi.Mode()&0o100 == 0 {
			t.Error("the exec bit was not repaired")
		}
		// And a further install over the repaired tree changes nothing.
		if res, err = v.Install(context.Background(), env, in111, false); err != nil || hasStep(res, "plugin") {
			t.Errorf("after the repair: %+v %v", res, err)
		}
	}
}

// errorsAsInstallError reports err is an *InstallError at stage.
func errorsAsInstallError(err error, stage Stage) bool {
	var ie *InstallError
	return errors.As(err, &ie) && ie.Stage == stage
}

// Uninstall and Installed: nothing there is a no-op; the generated plugin
// is installed and removed; a foreign plugin is neither installed nor
// removed.
func TestVibeUninstallAndInstalled(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "linux" // these tests pin the generator's linux form; the Windows form has TestVibeInstallWindowsForm
	home := t.TempDir()
	data := filepath.Join(home, "data")
	env := Env{Home: home}
	v := Vibe{}
	dir := VibePluginDir(filepath.Join(home, ".vibe"))

	if ok, err := v.Installed(context.Background(), env); err != nil || ok {
		t.Errorf("nothing installed: %v %v", ok, err)
	}
	if err := v.Uninstall(context.Background(), env); err != nil {
		t.Errorf("uninstall with nothing there: %v", err)
	}
	if _, err := v.Install(context.Background(), env, vibeIntegration(data, "1.0.0"), false); err != nil {
		t.Fatal(err)
	}
	if ok, err := v.Installed(context.Background(), env); err != nil || !ok {
		t.Errorf("installed: %v %v", ok, err)
	}
	if err := v.Uninstall(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the plugin dir stays: %v", err)
	}
	if ok, _ := v.Installed(context.Background(), env); ok {
		t.Error("still installed after uninstall")
	}

	// A foreign plugin is not backsight's: not installed, not removed.
	fdir := VibePluginDir(filepath.Join(home, ".vibe"))
	if err := os.MkdirAll(fdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fdir, "plugin.json"), []byte(`{"name":"backsight"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, _ := v.Installed(context.Background(), env); ok {
		t.Error("a foreign plugin reads as installed")
	}
	if err := v.Uninstall(context.Background(), env); err == nil {
		t.Error("a foreign plugin removed without a word")
	}
	if _, err := os.Stat(filepath.Join(fdir, "plugin.json")); err != nil {
		t.Error("the foreign plugin was removed")
	}
}

// The home: flag, then the variable, then ~/.vibe; a named home need not
// exist (Vibe creates it) but must not be a file; the recorded home is
// read back, never the shell's.
func TestVibeHome(t *testing.T) {
	v := Vibe{}
	home := t.TempDir()
	flag, shell := filepath.Join(home, "flag"), filepath.Join(home, "shell")
	env := func(val string) func(string) string {
		return func(k string) string {
			if k == "VIBE_HOME" {
				return val
			}
			return "x"
		}
	}
	for _, tc := range []struct {
		flag, shell, want string
	}{
		{flag, shell, flag},
		{"", shell, shell},
		{"", "", filepath.Join(home, ".vibe")},
	} {
		if got, err := v.ShellHome(home, tc.flag, env(tc.shell)); err != nil || got != tc.want {
			t.Errorf("flag %q shell %q: %q %v", tc.flag, tc.shell, got, err)
		}
	}
	// A named home that does not exist yet is fine (Vibe creates it),
	// relative or not; a file is not.
	if got, err := v.ShellHome(home, filepath.Join(home, "nope"), env("")); err != nil || got != filepath.Join(home, "nope") {
		t.Errorf("a not-yet-existing home: %q %v", got, err)
	}
	file := filepath.Join(home, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ShellHome(home, file, env("")); err == nil || !strings.Contains(err.Error(), "--vibe-home") {
		t.Errorf("a file as the home: %v", err)
	}
	if _, err := v.ShellHome("", "", env("")); err == nil {
		t.Error("no home directory at all accepted")
	}

	var st state.State
	if err := v.RecordHome(&st, flag); err != nil || st.ClientOf(harnessid.Vibe).Profile != flag || st.ClientOf(harnessid.ClaudeCode) != nil {
		t.Errorf("recorded %+v %v", st, err)
	}
	if got, err := v.RecordedHome(st); err != nil || got != flag {
		t.Errorf("read back %q %v", got, err)
	}
	if err := v.RecordHome(&st, "relative/dir"); err == nil {
		t.Error("a relative home recorded")
	}
	if got, _ := v.RecordedHome(state.State{}); got != "" {
		t.Errorf("nothing recorded: %q", got)
	}

	if !v.IsDefaultProfile(home, "") || !v.IsDefaultProfile(home, filepath.Join(home, ".vibe")) || v.IsDefaultProfile(home, flag) {
		t.Error("IsDefaultProfile")
	}
	// A symlink to ~/.vibe is the default profile too.
	if err := os.MkdirAll(filepath.Join(home, ".vibe"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "link")
	if err := os.Symlink(filepath.Join(home, ".vibe"), link); err == nil {
		if !v.IsDefaultProfile(home, link) {
			t.Error("a symlink to ~/.vibe is not the default profile")
		}
	}
	if l := v.Locate(Env{Home: home}); l.Dir != filepath.Join(home, ".vibe") || l.Settings != filepath.Join(home, ".vibe", "config.toml") || l.Conversations != filepath.Join(home, ".vibe", "logs", "session") {
		t.Errorf("Locate %+v", l)
	}
	if l := v.Locate(Env{Home: home, Profile: flag}); l.Dir != flag || l.Settings != filepath.Join(flag, "config.toml") || l.Conversations != filepath.Join(flag, "logs", "session") {
		t.Errorf("Locate %+v", l)
	}
}

// HookCommand: the shim quoted for sh, then hook --harness vibe <event>,
// the event the last word (vibe.go's contract, 0104's generator rule).
func TestVibeHookCommand(t *testing.T) {
	v := Vibe{}
	cmd, err := v.HookCommand("/d/bin/current", EventStop, false)
	if err != nil {
		t.Fatal(err)
	}
	if cmd != "'/d/bin/current' hook --harness vibe stop" {
		t.Errorf("%q", cmd)
	}
	spaced, err := v.HookCommand("/d/my bin/current", EventPreToolUse, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(spaced, " hook --harness vibe pre-tool-use") || !strings.HasPrefix(spaced, "'") {
		t.Errorf("a shim with a space: %q", spaced)
	}
	for _, e := range v.Events() {
		cmd, err := v.HookCommand("/d/bin/current", e.Event, false)
		if err != nil || !strings.HasSuffix(cmd, " hook --harness vibe "+e.Event) {
			t.Errorf("%s: %q %v", e.Event, cmd, err)
		}
	}
	// Windows: the sh form again (Vibe runs the command through Git Bash,
	// which it auto-detects via host_command_environment_mode, phase 3b),
	// the shim path in forward
	// slashes — bash runs a C:/…/current.exe directly. The conversion must
	// hold on any host, vibeGOOS being test-overridden.
	win, err := v.HookCommand(`C:\Users\bstest\data\bin\current.exe`, EventStop, true)
	if err != nil {
		t.Fatal(err)
	}
	if win != "'C:/Users/bstest/data/bin/current.exe' hook --harness vibe stop" {
		t.Errorf("windows: %q", win)
	}
	// A shim already in forward slashes is left as is.
	if win, err := v.HookCommand("C:/Users/bstest/data/bin/current.exe", EventStop, true); err != nil || win != "'C:/Users/bstest/data/bin/current.exe' hook --harness vibe stop" {
		t.Errorf("windows, forward slashes already: %q %v", win, err)
	}
}

// Drift: none for an install as recorded with the keys written; the
// version for another binary, the files edited, a missing shim, the
// approval keys gone.
func TestVibeDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the shim is a symlink here")
	}
	home := t.TempDir()
	data := filepath.Join(home, "data")
	env := Env{Home: home}
	v := Vibe{}
	in := vibeIntegration(data, "1.0.0")
	res, err := v.Install(context.Background(), env, in, false)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(data, "bin", "1.0.0-abc", "backsight")
	_ = os.MkdirAll(filepath.Dir(target), 0o755)
	_ = os.WriteFile(target, nil, 0o755)
	if err := os.Symlink(target, in.Shim); err != nil {
		t.Fatal(err)
	}
	// The approval keys written, as the caller writes them through the
	// config editor.
	vibeHome := filepath.Join(home, ".vibe")
	settings := filepath.Join(vibeHome, "config.toml")
	keys, _, err := vibecfg.SetApprovalKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, keys, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := Recorded{Version: res.Version, ShimTarget: target, Data: data, Home: filepath.Dir(data), BinaryVersion: "1.0.0"}
	if d := v.Drift(env, rec, nil); d != nil {
		t.Errorf("drift on a clean install: %v", d)
	}
	if d := v.Drift(env, Recorded{}, nil); d != nil {
		t.Errorf("never installed: %v", d)
	}
	// A lost exec bit with unchanged contents is reported, and restoring
	// it clears the claim.
	wrapper := filepath.Join(VibePluginDir(vibeHome), vibeWrapperName())
	if err := os.Chmod(wrapper, 0o644); err != nil {
		t.Fatal(err)
	}
	if d := v.Drift(env, rec, nil); len(d) != 1 || !strings.Contains(d[0], "not executable") {
		t.Errorf("lost exec bit: %v", d)
	}
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	if d := v.Drift(env, rec, nil); d != nil {
		t.Errorf("bit restored: %v", d)
	}
	// A file this generation did not produce is named in the claim.
	extra := filepath.Join(VibePluginDir(vibeHome), "notes.txt")
	if err := os.WriteFile(extra, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d := v.Drift(env, rec, nil); len(d) != 1 || !strings.Contains(d[0], "notes.txt") {
		t.Errorf("extra file: %v", d)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	newer := rec
	newer.BinaryVersion = "1.1.0"
	if d := v.Drift(env, newer, nil); len(d) != 1 || !strings.Contains(d[0], "not this binary's") {
		t.Errorf("another binary: %v", d)
	}
	// An edited generated file.
	hooks := filepath.Join(VibePluginDir(vibeHome), "ai.mistral.vibe", "hooks.toml")
	_ = os.WriteFile(hooks, []byte("# edited\n"), 0o644)
	if d := v.Drift(env, rec, nil); len(d) != 1 || !strings.Contains(d[0], "files in") {
		t.Errorf("edited files: %v", d)
	}
	// The keys gone, and the shim missing.
	_ = os.WriteFile(settings, []byte("active_model = \"x\"\n"), 0o600)
	_ = os.Remove(target)
	d := v.Drift(env, rec, nil)
	if len(d) != 3 || !strings.Contains(d[1], "missing") || !strings.Contains(d[2], "approval keys") {
		t.Errorf("missing shim, keys gone: %v", d)
	}
	// An unreadable config.toml claims nothing about the keys.
	_ = os.Remove(settings)
	if d := v.Drift(env, rec, nil); len(d) != 2 {
		t.Errorf("no config.toml: %v", d)
	}
}

// The approval keys are exactly the four memory tools' under Vibe's naming:
// mcp_backsight.<tool> gates as [tools.backsight_<tool>] (0104 D5,
// verified on the plugin path in block 3).
func TestVibeApprovalKeysMatchTheTools(t *testing.T) {
	want := map[string]bool{}
	for _, name := range (Vibe{}).ToolNames() {
		tool := strings.TrimPrefix(name, "mcp_"+VibeServer+".")
		if tool == name {
			t.Fatalf("tool %q does not carry the prefix", name)
		}
		want[VibeServer+"_"+tool] = true
	}
	if len(want) != len(vibecfg.ApprovalKeys) {
		t.Fatalf("tools %v, keys %v", want, vibecfg.ApprovalKeys)
	}
	for _, k := range vibecfg.ApprovalKeys {
		if !want[k] {
			t.Errorf("key %q names no memory tool", k)
		}
	}
}

// The Windows form (0104 D2, phase 3a): generation no longer refuses. The
// wrapper is a copy of the shim binary named current.exe inside the plugin
// root (Vibe spawns the MCP stdio command with CreateProcess, which cannot
// start an sh script), mcp.json's command is "./current.exe", and the hook
// commands take the sh form with the shim in forward slashes (Git Bash).
// The shim here is a real file on disk: the wrapper's bytes are its bytes.
func TestVibeInstallWindowsForm(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "windows"
	home := t.TempDir()
	data := filepath.Join(home, "data")
	shim := filepath.Join(data, "bin", plugin.ShimName("windows")) // current.exe
	bin := []byte("MZ-fake-shim-binary-v1")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, bin, 0o755); err != nil {
		t.Fatal(err)
	}
	in := Integration{Data: data, Home: filepath.Dir(data), Shim: shim, BinaryVersion: "1.0.0"}
	env := Env{Home: home}
	v := Vibe{}
	dir := VibePluginDir(filepath.Join(home, ".vibe"))
	ctx := context.Background()

	// Plan: the step is reported, nothing is written.
	res, err := v.Install(ctx, env, in, true)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStep(res, "plugin") || res.Version != VibeVersion("1.0.0", shim) {
		t.Errorf("plan: %+v", res)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("plan wrote the plugin: %v", err)
	}

	// The first install writes the tree, the wrapper a copy of the shim.
	res, err = v.Install(ctx, env, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if !hasStep(res, "plugin") {
		t.Errorf("first install: %+v", res)
	}
	for _, p := range []string{"plugin.json", "mcp.json", "current.exe", filepath.Join("ai.mistral.vibe", "hooks.toml")} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("the tree is not written: %s: %v", p, err)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "current.exe")); err != nil || !bytes.Equal(raw, bin) {
		t.Errorf("current.exe is not a copy of the shim: %v %q", err, raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "backsight-shim")); !os.IsNotExist(err) {
		t.Errorf("the Unix script wrapper is in the Windows tree: %v", err)
	}
	var mcp struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "mcp.json")); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(raw, &mcp); err != nil {
		t.Fatal(err)
	}
	srv := mcp.MCPServers[VibeServer]
	if srv.Type != "stdio" || srv.Command != "./current.exe" || strings.Join(srv.Args, " ") != "mcp --harness vibe" {
		t.Errorf("mcp.json server %+v", srv)
	}
	if srv.Env["BACKSIGHT_HOME"] != in.Home {
		t.Errorf("env %v, want the home root %q", srv.Env, in.Home)
	}
	// The hook commands run the shim sh-quoted, in forward slashes.
	raw, err := os.ReadFile(filepath.Join(dir, "ai.mistral.vibe", "hooks.toml"))
	if err != nil {
		t.Fatal(err)
	}
	entries := decodeHooks(t, raw)
	if len(entries) != len(v.Events()) {
		t.Fatalf("%d hook entries, %d ruled rows", len(entries), len(v.Events()))
	}
	prefix := "'" + strings.ReplaceAll(shim, `\`, "/") + "' "
	for i, e := range entries {
		if !strings.HasPrefix(e.Command, prefix) || !strings.HasSuffix(e.Command, " hook --harness vibe "+v.Events()[i].Event) {
			t.Errorf("row %d: command %q, want the forward-slash shim then the event", i, e.Command)
		}
	}

	// The second install changes nothing.
	if res, err = v.Install(ctx, env, in, false); err != nil || hasStep(res, "plugin") {
		t.Errorf("second install: %+v %v", res, err)
	}

	// A changed shim binary rewrites the wrapper copy (the byte compare
	// sees it, though the path and the version did not move).
	bin2 := []byte("MZ-fake-shim-binary-v2")
	if err := os.WriteFile(shim, bin2, 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err = v.Install(ctx, env, in, false); err != nil || !hasStep(res, "plugin") {
		t.Errorf("a changed shim: %+v %v", res, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "current.exe")); !bytes.Equal(raw, bin2) {
		t.Errorf("current.exe was not rewritten: %q", raw)
	}
	if res, err = v.Install(ctx, env, in, false); err != nil || hasStep(res, "plugin") {
		t.Errorf("after the rewrite: %+v %v", res, err)
	}

	// A missing shim fails the install at Prepared, loudly, and leaves
	// the installed tree alone: the wrapper cannot be copied.
	if err := os.Remove(shim); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Install(ctx, env, in, false); err == nil || !strings.Contains(err.Error(), "copy of the shim") {
		t.Errorf("a missing shim: %v", err)
	} else if !errorsAsInstallError(err, Prepared) {
		t.Errorf("a missing shim is not a Prepared InstallError: %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "current.exe")); !bytes.Equal(raw, bin2) {
		t.Errorf("the failed install touched the tree: %q", raw)
	}
}

// A plan on a Windows FIRST install, with no shim on disk (the shim step of
// the same run has not installed it yet): the plan must not error — it
// writes nothing and has no existing tree to compare — and must report the
// plugin step. The real install without the binary still refuses.
func TestVibeInstallWindowsPlanFirstInstall(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "windows"
	home := t.TempDir()
	data := filepath.Join(home, "data")
	// No shim on disk: nothing has installed it yet.
	in := Integration{Data: data, Home: filepath.Dir(data), Shim: filepath.Join(data, "bin", plugin.ShimName("windows")), BinaryVersion: "1.0.0"}
	env := Env{Home: home}
	v := Vibe{}
	dir := VibePluginDir(filepath.Join(home, ".vibe"))
	ctx := context.Background()

	res, err := v.Install(ctx, env, in, true)
	if err != nil {
		t.Fatalf("plan without the shim on disk: %v", err)
	}
	if !hasStep(res, "plugin") {
		t.Errorf("the plan reports no plugin step: %+v", res)
	}
	if res.Version != VibeVersion("1.0.0", in.Shim) {
		t.Errorf("plan version %q", res.Version)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the plan wrote the plugin: %v", err)
	}

	// The real install without the shim binary still refuses, loudly.
	if _, err := v.Install(ctx, env, in, false); err == nil || !strings.Contains(err.Error(), "copy of the shim") {
		t.Errorf("the real install without the shim binary: %v", err)
	} else if !errorsAsInstallError(err, Prepared) {
		t.Errorf("the refusal is not a Prepared InstallError: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the refused install wrote the plugin: %v", err)
	}
}

// The first-install plan exception stops at an existing tree. With the shim
// deleted after an install, both plan and real install fail at Prepared
// rather than the plan reporting a wrapper change it cannot produce; the
// installed wrapper stays byte-identical. The other boundary is
// TestVibeInstallWindowsPlanFirstInstall: no tree and no shim, plan succeeds.
func TestVibeInstallWindowsPlanExistingTreeMissingShim(t *testing.T) {
	defer func(old string) { vibeGOOS = old }(vibeGOOS)
	vibeGOOS = "windows"
	home := t.TempDir()
	data := filepath.Join(home, "data")
	shim := filepath.Join(data, "bin", plugin.ShimName("windows"))
	bin := []byte("MZ-fake-shim-binary")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, bin, 0o755); err != nil {
		t.Fatal(err)
	}
	in := Integration{Data: data, Home: filepath.Dir(data), Shim: shim, BinaryVersion: "1.0.0"}
	env := Env{Home: home}
	v := Vibe{}
	dir := VibePluginDir(filepath.Join(home, ".vibe"))
	ctx := context.Background()
	if _, err := v.Install(ctx, env, in, false); err != nil {
		t.Fatalf("install the existing tree: %v", err)
	}
	wrapper := filepath.Join(dir, "current.exe")
	before, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(shim); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		plan bool
	}{{"plan", true}, {"real install", false}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := v.Install(ctx, env, in, tc.plan); err == nil || !strings.Contains(err.Error(), "copy of the shim") {
				t.Errorf("existing tree without the shim: %v", err)
			} else if !errorsAsInstallError(err, Prepared) {
				t.Errorf("the refusal is not a Prepared InstallError: %v", err)
			}
		})
	}
	after, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Errorf("the failed installs touched current.exe: before %q, after %q", before, after)
	}
}
