package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
)

// With Mistral Vibe wired, update apply runs the new binary's client
// install --vibe in the recorded home: the plugin is regenerated at the
// new version, and the restart hint names Vibe.
func TestUpdateApplyUpdatesVibe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, _, bins := installedAt(t, "0.1.0")
	d := pathsOf(home)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	src := t.TempDir()
	signedRelease(t, src, "0.2.0", trustTestKey(t), relOpts{})
	code, out, _ := run(t, "update", "apply", "--source", src, "--json")
	if code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if bins.ran("0.2.0 client install --vibe") != 1 {
		t.Errorf("binary calls %q", bins.calls)
	}
	st, _ := state.Load(d.StateFile())
	if c := st.ClientOf(harnessid.Vibe); c == nil || !strings.HasPrefix(c.PluginVersion, "0.2.0") {
		t.Errorf("Vibe's version %+v", c)
	}
	if !strings.Contains(out, "client install --vibe: plugin regenerated") {
		t.Errorf("no vibe step: %s", out)
	}
	if !strings.Contains(out, "restart Claude Code (or /reload-plugins) and Mistral Vibe") {
		t.Errorf("restart hint: %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".vibe", "plugins", "backsight", "plugin.json"))
	if err != nil || !strings.Contains(string(raw), "0.2.0") {
		t.Errorf("plugin.json: %v %s", err, raw)
	}
}

// A failed Vibe step rolls the update back, the previous binary wiring
// Vibe again.
func TestUpdateApplyFailingVibeStepRollsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, _, bins := installedAt(t, "0.1.0")
	d := pathsOf(home)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	old := shimOf(t, d)
	src := t.TempDir()
	signedRelease(t, src, "0.2.0", trustTestKey(t), relOpts{})
	bins.fail["0.2.0 client install --vibe"] = output.Blocked
	code, out, _ := run(t, "update", "apply", "--source", src, "--json")
	if code != output.RolledBack {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if shimOf(t, d) != old || bins.ran("0.1.0 client install --vibe") != 1 {
		t.Errorf("shim %s, calls %q", shimOf(t, d), bins.calls)
	}
}

// A failure AFTER the plugin write still rolls the update back, Vibe
// included. The refused-rule (a child exit 10/2 wrote nothing, so the
// rollback has nothing of Vibe's to put back) is coupled to exit codes,
// not to what was written: every exit-10/2 path of client install --vibe
// today precedes the plugin write, and this test is the tripwire for a
// future edit that moves one after it — mutating the state-recording
// failure below to exit 10 makes this test fail (block 10, the block-9
// reviewer's candidate (a)). The seam: the state file is corrupted for
// the duration of the child call only, so the install fails at its
// state recording, after the plugin write and the approval keys.
func TestUpdateApplyPostWriteVibeFailureRollsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, _, bins := installedAt(t, "0.1.0")
	d := pathsOf(home)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	old := shimOf(t, d)
	src := t.TempDir()
	signedRelease(t, src, "0.2.0", trustTestKey(t), relOpts{})

	stateFile := d.StateFile()
	var saved []byte
	bins.before = func(ctx context.Context, line string) {
		if !strings.HasPrefix(line, "0.2.0 client install --vibe") {
			return
		}
		var err error
		if saved, err = os.ReadFile(stateFile); err != nil {
			t.Errorf("read state: %v", err)
		}
		if err := os.WriteFile(stateFile, []byte("not json {"), 0o600); err != nil {
			t.Errorf("corrupt state: %v", err)
		}
	}
	bins.after = func(line string, code int) {
		if !strings.HasPrefix(line, "0.2.0 client install --vibe") {
			return
		}
		if err := os.WriteFile(stateFile, saved, 0o600); err != nil {
			t.Errorf("restore state: %v", err)
		}
	}
	code, out, _ := run(t, "update", "apply", "--source", src, "--json")
	if code != output.RolledBack {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if shimOf(t, d) != old {
		t.Errorf("shim %s, want %s", shimOf(t, d), old)
	}
	if bins.ran("0.1.0 client install --vibe") != 1 {
		t.Errorf("the way-back did not re-run the old install: %q", bins.calls)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".vibe", "plugins", "backsight", "plugin.json"))
	if err != nil || !strings.Contains(string(raw), "0.1.0") || strings.Contains(string(raw), "0.2.0") {
		t.Errorf("the plugin was not put back: %v %s", err, raw)
	}
}

// The plan names the Vibe step; a machine without Vibe has none.
func TestUpdateApplyPlanNamesVibe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	_, _, _ = installedAt(t, "0.1.0")
	src := t.TempDir()
	signedRelease(t, src, "0.2.0", trustTestKey(t), relOpts{})
	_, out, _ := run(t, "update", "apply", "--source", src, "--plan", "--json")
	if strings.Contains(out, `"name":"vibe"`) {
		t.Errorf("a plan without Vibe names it: %s", out)
	}
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	setBuild(t, "0.1.0", "abc1234")
	_, out, _ = run(t, "update", "apply", "--source", src, "--plan", "--json")
	if !strings.Contains(out, "client install --vibe") {
		t.Errorf("plan: %s", out)
	}
}

// A file the new generation did not produce sits in the plugin directory:
// the update refuses, naming exactly that file and offering its removal,
// and rolls back without touching the plugin (nothing was written).
func TestUpdateApplyVibeConflictOffersTheNamedFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, _, bins := installedAt(t, "0.1.0")
	d := pathsOf(home)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	old := shimOf(t, d)
	extra := filepath.Join(home, ".vibe", "plugins", "backsight", "notes.txt")
	if err := os.WriteFile(extra, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	signedRelease(t, src, "0.2.0", trustTestKey(t), relOpts{})
	code, out, _ := run(t, "update", "apply", "--source", src, "--json")
	if code != output.NeedsUser {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if !strings.Contains(out, "notes.txt") {
		t.Errorf("the file is not named: %s", out)
	}
	if !strings.Contains(out, "rm -- ") || !strings.Contains(out, extra) {
		t.Errorf("no removal offer naming exactly the file: %s", out)
	}
	// Nothing of the plugin was written: the shim is back, the file stays,
	// and the previous binary's install did not have to run.
	if shimOf(t, d) != old {
		t.Errorf("shim %s, want %s", shimOf(t, d), old)
	}
	if raw, _ := os.ReadFile(extra); string(raw) != "mine" {
		t.Error("the extra file was deleted")
	}
	if bins.ran("0.1.0 client install --vibe") != 0 {
		t.Errorf("the previous install ran although nothing was written: %q", bins.calls)
	}
	if raw, _ := os.ReadFile(filepath.Join(home, ".vibe", "plugins", "backsight", "plugin.json")); !strings.Contains(string(raw), "0.1.0") {
		t.Errorf("the plugin was regenerated: %s", raw)
	}
}

// The same conflict in a plan offers no removal: a plan writes nothing
// and proposes no action, and stays blocked naming the file.
func TestClientInstallVibePlanConflictOffersNoAction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	extra := filepath.Join(home, ".vibe", "plugins", "backsight", "notes.txt")
	if err := os.WriteFile(extra, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "client", "install", "--vibe", "--plan", "--json")
	if code != output.Blocked || !strings.Contains(out, "notes.txt") || strings.Contains(out, "rm -- ") {
		t.Errorf("exit %d %s", code, out)
	}
	if raw, _ := os.ReadFile(extra); string(raw) != "mine" {
		t.Error("the extra file was deleted")
	}
}

// client install --vibe over a plugin directory holding a file this
// generation did not produce refuses, naming the file and offering to
// remove exactly it; the file stays.
func TestClientInstallVibeConflictOffersTheNamedFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home := devInstall(t, true)
	withClaude(t)
	withVibeRunner(t, "3.2.9")
	installVibe(t)
	extra := filepath.Join(home, ".vibe", "plugins", "backsight", "notes.txt")
	if err := os.WriteFile(extra, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "client", "install", "--vibe", "--json")
	if code != output.NeedsUser || !strings.Contains(out, "notes.txt") || !strings.Contains(out, "rm -- ") || !strings.Contains(out, extra) {
		t.Errorf("exit %d %s", code, out)
	}
	if raw, _ := os.ReadFile(extra); string(raw) != "mine" {
		t.Error("the extra file was deleted")
	}
}
