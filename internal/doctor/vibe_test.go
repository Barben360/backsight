package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

const vibeFixtures = "../testdata/vibe/3.2.9/"

// The recorded root session of the store fixtures, and the now the checks
// judge against.
const vibeRootID = "bcd64888-1c5b-4b27-ad73-82d228501201"

var (
	vibeRootStart = time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	vibeNow       = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
)

// fakeVibeCLI answers the vibe commands doctor runs: --version only.
type fakeVibeCLI struct {
	version string // "" the recorded one
	missing bool
	fail    bool
}

func (f *fakeVibeCLI) run(_ context.Context, _ []string, args ...string) ([]byte, error) {
	if f.missing {
		return nil, harness.MissingError{Command: "vibe"}
	}
	if strings.Join(args, " ") != "--version" {
		return nil, errors.New("unexpected vibe " + strings.Join(args, " "))
	}
	if f.fail {
		return nil, errors.New("vibe --version: exit status 1")
	}
	if f.version != "" {
		return []byte("vibe " + f.version + "\n"), nil
	}
	return os.ReadFile(vibeFixtures + "model/version.txt")
}

// vibeFix is a doctor fixture where client install wired Mistral Vibe: the
// shim and the binary behind it, the plugin generated, the approval keys
// written, Vibe's state entry recorded.
type vibeFix struct {
	*fixture
	cli      *fakeVibeCLI
	vibeHome string
	shim     string
	target   string
}

func newVibeFix(t *testing.T) *vibeFix {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet: nothing is installed to check")
	}
	f := &vibeFix{fixture: newFixture(t), cli: &fakeVibeCLI{}}
	f.vibeHome = filepath.Join(f.home, ".vibe")
	data := f.env.Dirs.Data
	// The fixture's layout is a BACKSIGHT_HOME home (Data <root>/data,
	// Config <root>/config, …): name its root so the install writes the
	// mcp.json env literal and the drift check rebuilds with it, as
	// production does (block 9's env fix).
	root := filepath.Dir(data)
	f.env.Getenv = func(k string) string {
		if k == "BACKSIGHT_HOME" {
			return root
		}
		return ""
	}
	f.target = filepath.Join(data, "bin", "1.0.0", plugin.ShimName(runtime.GOOS))
	put(t, f.target, "the binary", 0o755)
	f.shim = filepath.Join(data, "bin", plugin.ShimName(runtime.GOOS))
	if err := os.Symlink(f.target, f.shim); err != nil {
		t.Fatal(err)
	}
	henv := harness.Env{Home: f.home, Run: f.cli.run}
	res, err := harness.Vibe{}.Install(context.Background(), henv, harness.Integration{Data: data, Home: root, Shim: f.shim, BinaryVersion: buildinfo.Version}, false)
	if err != nil {
		t.Fatal(err)
	}
	// The approval keys drift reads, written through the config editor's
	// own operation, as client install writes them.
	doc, _, err := vibecfg.SetApprovalKeys(nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(f.vibeHome, "config.toml"), string(doc), 0o600)
	sum := sha256Hex(t, "the binary")
	if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion, ShimTarget: f.target,
		Clients: map[string]*state.Client{harnessid.Vibe: {PluginVersion: res.Version, ShimSHA256: sum, WiredAt: vibeRootStart.Add(-time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	f.env.VibeRun = f.cli.run
	f.env.VibeTools = func(context.Context) (map[string]map[string]any, error) { return servedSchemas(), nil }
	f.env.Now = func() time.Time { return vibeNow }
	return f
}

// servedSchemas are the input-schema properties the memory server serves:
// each of the four tools declares the identity field the hook injects.
func servedSchemas() map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, name := range []string{"memory_search", "memory_read", "memory_store", "memory_credit"} {
		out[name] = map[string]any{harness.VibeCallSessionArg: map[string]any{"type": "string"}}
	}
	return out
}

// vibeSession writes a root session folder of the unified store: the
// CURRENT pointer and a listing summary whose session started at createdAt.
func (f *vibeFix) vibeSession(id string, createdAt time.Time) {
	f.t.Helper()
	dir := filepath.Join(f.vibeHome, "logs", "session", "unified", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	put(f.t, filepath.Join(dir, "CURRENT"), "abc123\n", 0o644)
	summary := `{"summary_version": 1, "entry": {"session_id": "` + id + `", "session": {"id": "` + id + `", "createdAt": ` +
		strconv.FormatInt(createdAt.UnixMilli(), 10) + `}, "metadata": {"parent_session_id": null}}}`
	put(f.t, filepath.Join(dir, "listing-summary.json"), summary, 0o644)
}

func (f *vibeFix) checks() map[string]Check {
	out := map[string]Check{}
	for _, c := range vibeChecks(context.Background(), f.env, vibeNow) {
		if _, dup := out[c.ID]; dup {
			f.t.Fatalf("%s twice", c.ID)
		}
		out[c.ID] = c
	}
	return out
}

func (f *vibeFix) check(id string) Check {
	f.t.Helper()
	c, ok := f.checks()[id]
	if !ok {
		f.t.Fatalf("no %s check", id)
	}
	return c
}

var vibeCheckIDs = []string{"vibe", "vibe-plugin", "vibe-drift", "vibe-hooks", "vibe-tools", "vibe-records", "vibe-mcp-name", "vibe-shim"}

// Vibe's checks come after Claude Code's wiring, in their order, only on a
// machine where Vibe is wired; a fully wired Vibe passes every one.
func TestVibeChecksOnlyWhereVibeIsWired(t *testing.T) {
	plain := newFixture(t)
	plain.env.VibeRun = (&fakeVibeCLI{}).run
	for _, c := range plain.run().Checks {
		if strings.HasPrefix(c.ID, "vibe") {
			t.Errorf("Vibe not wired, yet %s: %s", c.ID, c.Summary)
		}
	}
	// An entry without a plugin version is not a wired Vibe either.
	st := state.State{SchemaVersion: state.SchemaVersion, Clients: map[string]*state.Client{harnessid.Vibe: {}}}
	if err := state.Save(plain.env.Dirs.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	for _, c := range plain.run().Checks {
		if strings.HasPrefix(c.ID, "vibe") {
			t.Errorf("Vibe wired without a plugin version, yet %s: %s", c.ID, c.Summary)
		}
	}
	f := newVibeFix(t)
	var ids []string
	after := false
	for _, c := range f.run().Checks {
		after = after || c.ID == "client"
		if strings.HasPrefix(c.ID, "vibe") {
			if !after {
				t.Errorf("%s before the client check", c.ID)
			}
			ids = append(ids, c.ID)
			if c.Status != OK {
				t.Errorf("%s: %s %s (%s)", c.ID, c.Status, c.Summary, c.Detail)
			}
		}
	}
	if !slices.Equal(ids, vibeCheckIDs) {
		t.Errorf("checks %v, want %v", ids, vibeCheckIDs)
	}
}

// vibe: the recorded version passes; an older one fails, naming the
// minimum; no vibe command warns; a failing one warns; not asked says so.
func TestVibeVersionCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe"), OK, "Mistral Vibe 3.2.9")
	f.cli.version = "3.2.8"
	c := f.check("vibe")
	expect(t, c, Error, "older than 3.2.9")
	if !strings.Contains(c.Fix, "pip install") {
		t.Errorf("fix %q", c.Fix)
	}
	f.cli.version = ""
	f.cli.missing = true
	expect(t, f.check("vibe"), Warn, "the vibe command is not found")
	f.cli.missing = false
	f.cli.fail = true
	expect(t, f.check("vibe"), Warn, "cannot run vibe --version")
	f.cli.fail = false
	f.env.VibeRun = nil
	expect(t, f.check("vibe"), Info, "the vibe command is not asked here")
}

// vibe-plugin: installed and enabled passes; the plugin removed fails with
// its fix; disabled in config.toml warns; an unreadable config warns.
func TestVibePluginCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-plugin"), OK, "installed and enabled")
	if err := os.RemoveAll(harness.VibePluginDir(f.vibeHome)); err != nil {
		t.Fatal(err)
	}
	c := f.check("vibe-plugin")
	expect(t, c, Error, "not installed")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
	f = newVibeFix(t)
	put(t, filepath.Join(f.vibeHome, "config.toml"), "disabled_plugins = [\"backsight\"]\n", 0o600)
	c = f.check("vibe-plugin")
	expect(t, c, Warn, "does not run it")
	if !strings.Contains(c.Detail, "disabled_plugins") {
		t.Errorf("detail %q", c.Detail)
	}
	put(t, filepath.Join(f.vibeHome, "config.toml"), "not = [valid\n", 0o600)
	expect(t, f.check("vibe-plugin"), Warn, "cannot tell whether Mistral Vibe runs backsight's plugin")
}

// vibe-drift: the generated tree passes; a changed plugin file, a lost
// approval key and a missing shim are reported, each with its fix.
func TestVibeDriftCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-drift"), OK, "matches this binary")
	wrapper := filepath.Join(harness.VibePluginDir(f.vibeHome), "backsight-shim")
	put(t, wrapper, "#!/bin/sh\nexit 1\n", 0o755)
	c := f.check("vibe-drift")
	expect(t, c, Warn, "drifted")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
	f = newVibeFix(t)
	put(t, filepath.Join(f.vibeHome, "config.toml"), "[tools.backsight_memory_search]\npermission = \"always\"\n", 0o600)
	c = f.check("vibe-drift")
	expect(t, c, Warn, "drifted")
	if !strings.Contains(c.Detail, "approval keys") {
		t.Errorf("detail %q", c.Detail)
	}
	f = newVibeFix(t)
	if err := os.Remove(f.shim); err != nil {
		t.Fatal(err)
	}
	c = f.check("vibe-drift")
	expect(t, c, Error, "the shim")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
}

// vibe-hooks: no session since wired passes; a session that ran no hook
// fails; a recorded run of that session passes; a session from before the
// wiring is not judged; no wiring time is not judged either.
func TestVibeHooksCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-hooks"), OK, "no Mistral Vibe session to judge")
	f.vibeSession(vibeRootID, vibeRootStart)
	c := f.check("vibe-hooks")
	expect(t, c, Error, "started 2026-12-30 10:00 UTC ran none of backsight's hooks")
	if !strings.Contains(c.Detail, "none recorded") || !strings.Contains(c.Fix, "plugin is enabled") {
		t.Errorf("detail %q fix %q", c.Detail, c.Fix)
	}
	// A session start of that session: its hooks ran.
	state.RecordHookRun(f.env.Dirs, harnessid.Vibe, vibeRootID, vibeRootStart.Add(20*time.Second))
	expect(t, f.check("vibe-hooks"), OK, "ran on the latest Mistral Vibe session")
	// A session start older than the session, for another session: failed.
	state.RecordHookRun(f.env.Dirs, harnessid.Vibe, "00000000-0000-7000-8000-000000000000", vibeRootStart.Add(-time.Hour))
	expect(t, f.check("vibe-hooks"), Error, "ran none of backsight's hooks")
	// A session from before Vibe was wired is not judged.
	st, _ := state.Load(f.env.Dirs.StateFile())
	st.ClientOf(harnessid.Vibe).WiredAt = vibeRootStart.Add(time.Minute)
	if err := state.Save(f.env.Dirs.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	expect(t, f.check("vibe-hooks"), OK, "no Mistral Vibe session to judge")
	// Wired by an earlier version, with no wiring time: not judged, never
	// failed.
	st.ClientOf(harnessid.Vibe).WiredAt = time.Time{}
	if err := state.Save(f.env.Dirs.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	c = f.check("vibe-hooks")
	expect(t, c, Info, "not judged")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
}

// vibe-tools: the schemas declaring the identity field pass; a tool without
// it fails; a tool not served fails (memory_credit aside, served only while
// feedback is on); a server that cannot be listed warns.
func TestVibeToolsCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-tools"), OK, "declare the field")
	schemas := servedSchemas()
	delete(schemas, "memory_credit")
	f.env.VibeTools = func(context.Context) (map[string]map[string]any, error) { return schemas, nil }
	expect(t, f.check("vibe-tools"), OK, "declare the field")
	schemas = servedSchemas()
	delete(schemas["memory_store"], harness.VibeCallSessionArg)
	f.env.VibeTools = func(context.Context) (map[string]map[string]any, error) { return schemas, nil }
	c := f.check("vibe-tools")
	expect(t, c, Error, "do not declare the field")
	if !strings.Contains(c.Detail, "memory_store") || !strings.Contains(c.Detail, harness.VibeCallSessionArg) {
		t.Errorf("detail %q", c.Detail)
	}
	if !strings.Contains(c.Fix, "update apply") {
		t.Errorf("fix %q", c.Fix)
	}
	schemas = servedSchemas()
	delete(schemas, "memory_read")
	f.env.VibeTools = func(context.Context) (map[string]map[string]any, error) { return schemas, nil }
	expect(t, f.check("vibe-tools"), Error, "do not declare the field")
	f.env.VibeTools = func(context.Context) (map[string]map[string]any, error) { return nil, errors.New("closed") }
	expect(t, f.check("vibe-tools"), Warn, "cannot list the memory server's tools")
}

// vibeUnknown is a flush's count of unknown Vibe session records.
func vibeUnknown(at time.Time, client, types string) string {
	return `{"ts":"` + at.UTC().Format(time.RFC3339Nano) + `","event":"transcript_unknown","client":"` + client + `","types":` + types + "}"
}

// vibe-records: none passes; a type seen last week too is information; a
// new type warns. Another tool's unknown records are not Vibe's.
func TestVibeRecordsCheck(t *testing.T) {
	f := newVibeFix(t)
	dir := f.env.Dirs.TelemetryDir()
	tel := filepath.Join(dir, "events-2026-12.jsonl")
	put(t, tel, vibeUnknown(vibeNow.Add(-time.Hour), "codex", `{"odd":3}`)+"\n", 0o600)
	expect(t, f.check("vibe-records"), OK, "no unknown Mistral Vibe session records")
	put(t, tel, vibeUnknown(vibeNow.Add(-time.Hour), "vibe", `{"thread_rename":2}`)+"\n"+vibeUnknown(vibeNow.Add(-8*24*time.Hour), "vibe", `{"thread_rename":2}`)+"\n", 0o600)
	expect(t, f.check("vibe-records"), Info, "2 unknown Mistral Vibe session records this week (2 last week): thread_rename")
	put(t, tel, vibeUnknown(vibeNow.Add(-time.Hour), "vibe", `{"new_kind":1}`)+"\n", 0o600)
	c := f.check("vibe-records")
	expect(t, c, Warn, "new_kind")
	if !strings.Contains(c.Fix, "session format") {
		t.Errorf("fix %q", c.Fix)
	}
}

// vibe-mcp-name: no server of the user's named backsight passes; one named
// backsight warns, and one whose name only normalizes to it warns too; an
// unreadable config warns.
func TestVibeNameCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-mcp-name"), OK, "no other MCP server named backsight")
	put(t, filepath.Join(f.vibeHome, "config.toml"), "[[mcp_servers]]\nname = \"files\"\ncommand = \"npx\"\n", 0o600)
	expect(t, f.check("vibe-mcp-name"), OK, "no other MCP server named backsight")
	put(t, filepath.Join(f.vibeHome, "config.toml"), "[[mcp_servers]]\nname = \"backsight\"\ncommand = \"npx\"\n", 0o600)
	c := f.check("vibe-mcp-name")
	expect(t, c, Warn, "another MCP server named backsight")
	if !strings.Contains(c.Detail, harness.VibeCallSessionArg) || !strings.Contains(c.Fix, "rename or remove") {
		t.Errorf("detail %q fix %q", c.Detail, c.Fix)
	}
	// A name that only normalizes to backsight clashes the same way.
	put(t, filepath.Join(f.vibeHome, "config.toml"), "[[mcp_servers]]\nname = \"backsight!\"\ncommand = \"npx\"\n", 0o600)
	expect(t, f.check("vibe-mcp-name"), Warn, "another MCP server named backsight!")
	// Several clashing servers are all named.
	put(t, filepath.Join(f.vibeHome, "config.toml"), "[[mcp_servers]]\nname = \"backsight\"\ncommand = \"npx\"\n\n[[mcp_servers]]\nname = \"backsight!\"\ncommand = \"npx\"\n", 0o600)
	expect(t, f.check("vibe-mcp-name"), Warn, "another MCP server named backsight, backsight!")
	put(t, filepath.Join(f.vibeHome, "config.toml"), "not = [valid\n", 0o600)
	expect(t, f.check("vibe-mcp-name"), Warn, "cannot list Mistral Vibe's MCP servers")
}

// vibe-shim: the recorded program passes; not recorded says so; a replaced
// program warns; a missing shim fails.
func TestVibeShimCheck(t *testing.T) {
	f := newVibeFix(t)
	expect(t, f.check("vibe-shim"), OK, "the one recorded")
	st, _ := state.Load(f.env.Dirs.StateFile())
	st.ClientOf(harnessid.Vibe).ShimSHA256 = ""
	if err := state.Save(f.env.Dirs.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	c := f.check("vibe-shim")
	expect(t, c, Info, "was not recorded")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
	st.ClientOf(harnessid.Vibe).ShimSHA256 = sha256Hex(t, "another binary")
	if err := state.Save(f.env.Dirs.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	c = f.check("vibe-shim")
	expect(t, c, Warn, "is not the one recorded")
	if !strings.Contains(c.Fix, "client install --vibe") {
		t.Errorf("fix %q", c.Fix)
	}
	if err := os.Remove(f.shim); err != nil {
		t.Fatal(err)
	}
	expect(t, f.check("vibe-shim"), Error, "cannot read the program behind the shim")
}
