package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
)

const vibeOptinSession = "b6e50000-0000-4000-8000-000000000006" // session-resume/

// vibeStoreAtHome puts the recorded resume store in home's default Vibe
// home (~/.vibe/logs/session/unified/<id>/), the way a real Vibe home
// holds it.
func vibeStoreAtHome(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, ".vibe", "logs", "session", "unified", vibeOptinSession)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS("../testdata/vibe/3.2.9/session-resume")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Recording Vibe's conversations is opt-in like Codex's (0104 D6, the
// Codex recording-consent ruling): a machine that never wired Vibe lists,
// surveys and flushes nothing of ~/.vibe, whatever it holds — the
// done-when's guard row; once the state entry names a plugin version, its
// stores are listed, surveyed and flushed. The `client install --vibe`
// flag that records the entry is block 9's (#511); the test writes the
// entry directly, as the Codex opt-in test does.
func TestVibeStoresAreReadOnlyOnceWired(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withClock(t, time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)) // retain_since before the store's records
	run(t, "jobs", "tick")
	withClock(t, time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)) // a day on: the records are settled
	vibeStoreAtHome(t, home)

	vibe := harness.Vibe{}
	if got := conversations(home, vibe); len(got) != 0 {
		t.Errorf("unwired: listed %v", got)
	}
	ids, send := waitingSessions(t)
	if slices.Contains(ids, vibeOptinSession) || send != 0 {
		t.Errorf("unwired: waiting %v, backfill would send %d", ids, send)
	}
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || cursorFor(home, vibeOptinSession) {
		t.Errorf("unwired: jobs tick exit %d, flushed the store: %s", code, out)
	}

	// Wired (what client install --vibe will record, #511): listed,
	// surveyed, flushed.
	if err := state.Update(pathsOf(home), "test", func(s *state.State) error {
		s.ClientFor(harnessid.Vibe).PluginVersion = "3.2.9"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := conversations(home, vibe)
	if len(got) != 1 || !strings.Contains(got[0], vibeOptinSession) {
		t.Errorf("wired: listed %v", got)
	}
	ids, send = waitingSessions(t)
	if !slices.Contains(ids, vibeOptinSession) || send != 1 {
		t.Errorf("wired: waiting %v, backfill would send %d", ids, send)
	}
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK {
		t.Fatalf("wired: jobs tick exit %d\n%s", code, out)
	}
	if !cursorFor(home, vibeOptinSession) {
		t.Error("wired: jobs tick recorded no cursor for the store")
	}
}
