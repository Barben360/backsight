package cli

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
)

// fakeVibeRunner answers `vibe --version` for the report's Vibe section.
type fakeVibeRunner struct {
	version string
	missing bool
}

func (f fakeVibeRunner) Run(_ context.Context, _ []string, args ...string) ([]byte, error) {
	if f.missing {
		return nil, harness.ErrMissing
	}
	if strings.Join(args, " ") != "--version" {
		return nil, errors.New("unexpected vibe " + strings.Join(args, " "))
	}
	return []byte("vibe " + f.version + "\n"), nil
}

// The report's Vibe section: none while Vibe is not wired; once wired, the
// command's version, the integration's and where Mistral Vibe keeps the
// files backsight reads and adds; a home outside the user's scrubbed as
// <vibe>, and the versions line naming it.
func TestReportVibeSection(t *testing.T) {
	home := devInstall(t, true)
	d := pathsOf(home)
	old := vibeRunner
	vibeRunner = fakeVibeRunner{version: "3.2.9"}
	t.Cleanup(func() { vibeRunner = old })

	// Not wired: no section, in the JSON and in the versions line.
	r := reportJSON(t)
	if r.Diagnostic.Vibe != nil {
		t.Errorf("not wired, yet a Vibe section: %+v", r.Diagnostic.Vibe)
	}
	if strings.Contains(r.Paste, "Mistral Vibe") {
		t.Errorf("not wired, yet the paste names Mistral Vibe:\n%s", r.Paste)
	}

	// An entry without a plugin version is not a wired Vibe either.
	st, err := state.Load(d.StateFile())
	if err != nil {
		st = state.State{SchemaVersion: state.SchemaVersion}
	}
	st.ClientFor(harnessid.Vibe) // an empty entry
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	if r := reportJSON(t); r.Diagnostic.Vibe != nil {
		t.Errorf("an entry without a plugin version, yet a Vibe section: %+v", r.Diagnostic.Vibe)
	}

	// Wired: the section names the versions and the paths.
	st.ClientFor(harnessid.Vibe).PluginVersion = "1.0.0+abc123"
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	r = reportJSON(t)
	v := r.Diagnostic.Vibe
	if v == nil {
		t.Fatal("wired, yet no Vibe section")
	}
	if v.Version != "3.2.9" || v.Plugin != "1.0.0+abc123" {
		t.Errorf("versions %+v", v)
	}
	// The paths read scrubbed, as every path of the report does. They use the
	// OS's separator (the report renders native paths, as the other report
	// tests expect through filepath.Join), so build the want the same way.
	if v.Home != filepath.Join("~", ".vibe") || v.Config != filepath.Join("~", ".vibe", "config.toml") ||
		v.Sessions != filepath.Join("~", ".vibe", "logs", "session") || v.PluginDir != filepath.Join("~", ".vibe", "plugins", "backsight") {
		t.Errorf("paths %+v", v)
	}
	u, _ := url.Parse(r.IssueURL)
	if body := u.Query().Get("body"); !strings.Contains(body, "Mistral Vibe 3.2.9 (plugin 1.0.0+abc123)") {
		t.Errorf("the versions line does not name Mistral Vibe:\n%s", body)
	}

	// A home outside the user's is scrubbed as <vibe>, named nowhere.
	outside := t.TempDir()
	st.ClientFor(harnessid.Vibe).Profile = outside
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "report", "--json")
	if code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if strings.Contains(out, outside) {
		t.Errorf("the outside Vibe home reached the report:\n%s", out)
	}
	r = reportJSON(t)
	if r.Diagnostic.Vibe == nil || r.Diagnostic.Vibe.Home != "<vibe>" ||
		r.Diagnostic.Vibe.Config != filepath.Join("<vibe>", "config.toml") || r.Diagnostic.Vibe.PluginDir != filepath.Join("<vibe>", "plugins", "backsight") {
		t.Errorf("the outside Vibe home is not scrubbed as <vibe>: %+v", r.Diagnostic.Vibe)
	}

	// The command missing: the section says so, and stays.
	vibeRunner = fakeVibeRunner{missing: true}
	st.ClientFor(harnessid.Vibe).Profile = ""
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	r = reportJSON(t)
	if r.Diagnostic.Vibe == nil || r.Diagnostic.Vibe.Version != "not found" {
		t.Errorf("no vibe command: %+v", r.Diagnostic.Vibe)
	}
}
