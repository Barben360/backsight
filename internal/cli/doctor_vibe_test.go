package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// withVibeProbes has doctor ask the (fake) vibe command and this binary's
// memory server, as the real probes do.
func withVibeProbes(t *testing.T) {
	t.Helper()
	old := probes
	probes = func(e *doctor.Env) {
		old(e)
		e.VibeRun = toolRunner(harnessid.Vibe)
		e.VibeTools = func(ctx context.Context) (map[string]map[string]any, error) {
			return servedInputSchemas(ctx, e.Dirs, e.Home, vibe)
		}
	}
	t.Cleanup(func() { probes = old })
}

// wireVibe fabricates what block 9's client install --vibe will record: the
// plugin generated in the home, the approval keys written, the shim and the
// binary behind it, and the state entry (version, shim's program, wiring
// time). Returns the home.
func wireVibe(t *testing.T, home string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet: nothing is installed to check")
	}
	d := pathsOf(home)
	vibeHome := filepath.Join(home, ".vibe")
	target := filepath.Join(d.Data, "bin", "1.0.0", plugin.ShimName(runtime.GOOS))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("the binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(d.Data, "bin", plugin.ShimName(runtime.GOOS))
	if err := os.Symlink(target, shim); err != nil {
		t.Fatal(err)
	}
	henv := harness.Env{Home: home, Run: fakeVibeRunner{version: "3.2.9"}.Run}
	// The test home is a BACKSIGHT_HOME home (isolate sets it): name its
	// root so the install writes the mcp.json env literal and the drift
	// check rebuilds with it, as production does (block 9's env fix,
	// d4b364c7) — without it the fixture drifts falsely.
	res, err := harness.Vibe{}.Install(context.Background(), henv, harness.Integration{Data: d.Data, Home: os.Getenv("BACKSIGHT_HOME"), Shim: shim, BinaryVersion: buildinfo.Version}, false)
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := vibecfg.SetApprovalKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vibeHome, "config.toml"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := fsutil.HashFile(shim)
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		st = state.State{SchemaVersion: state.SchemaVersion}
	}
	st.ShimTarget = target
	c := st.ClientFor(harnessid.Vibe)
	c.PluginVersion = res.Version
	c.ShimSHA256 = sum
	c.WiredAt = time.Now().Add(-time.Hour)
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
}

// The server doctor lists for Mistral Vibe is this binary's own: each memory
// tool's input schema declares the identity field the pre-tool hook injects
// (a server that lost it fails the vibe-tools check).
func TestServedInputSchemasAreTheServersOwn(t *testing.T) {
	home := devInstall(t, true)
	got, err := servedInputSchemas(context.Background(), pathsOf(home), home, vibe)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"memory_search", "memory_read", "memory_store", "memory_credit"} {
		props, ok := got[name]
		if !ok {
			t.Errorf("%s not served", name)
			continue
		}
		if _, ok := props[harness.VibeCallSessionArg]; !ok {
			t.Errorf("%s: the schema does not declare %s: %v", name, harness.VibeCallSessionArg, props)
		}
	}
}

// doctor on a machine with Vibe wired (as install left it) runs the eight
// vibe-* checks, and they pass: the version, the plugin installed and
// enabled, the files, the served tools' schemas, the name, the shim's
// program. The heartbeat is not judged (no session since the wiring).
func TestDoctorOnAVibeInstall(t *testing.T) {
	home := devInstall(t, true)
	withClaude(t)
	old := vibeRunner
	vibeRunner = fakeVibeRunner{version: "3.2.9"}
	t.Cleanup(func() { vibeRunner = old })
	wireVibe(t, home)
	withVibeProbes(t)
	_, checks := doctorChecks(t)
	for _, id := range []string{"vibe", "vibe-plugin", "vibe-drift", "vibe-tools", "vibe-records", "vibe-mcp-name", "vibe-shim"} {
		if got := checks[id]; got.Status != doctor.OK {
			t.Errorf("%s: %s %s (%s)", id, got.Status, got.Summary, got.Detail)
		}
	}
	if got := checks["vibe-hooks"]; got.Status != doctor.OK {
		t.Errorf("vibe-hooks: %s %s (%s)", got.Status, got.Summary, got.Detail)
	}
}
