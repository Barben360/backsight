package cli

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// A queued Vibe store whose Vibe home is no longer wired (its record removed
// by any path that does not purge the queue) is dropped by the backfill,
// never read or sent: no cursor, the queue empty, its total down. vibeUnheld,
// as codexUnheld for Codex (deep-review finding 1: only codexUnheld guarded
// the queue at tick time, so a Vibe store unwired without a purge was read
// and sent).
func TestBackfillDropsStoresOfAnUnwiredVibeHome(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	withClock(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	store := vibeStoreIn(t, home)
	sid := filepath.Base(store)
	wireVibeRecord(t, home)
	queueToolsBackfill(t, "--tools", "vibe")
	if b := backfillQueue(t, home); len(b.Sessions) != 1 || b.Sessions[0] != store {
		t.Fatalf("queued %+v", b)
	}
	// Vibe unwired by hand (its state entry removed): no purge ran, the way
	// setup --undo left the queue before finding 1 was fixed.
	if err := state.Update(pathsOf(home), "test", func(s *state.State) error {
		delete(s.Clients, harnessid.Vibe)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || cursorFor(home, sid) {
		t.Errorf("jobs tick exit %d, sent the store: %s", code, out)
	}
	if b := backfillQueue(t, home); len(b.Sessions) != 0 || b.Total != b.Done {
		t.Errorf("queue after tick %+v", b)
	}
}

// setup --undo unwires Vibe: this home's queued backfill sessions go with it,
// never read or sent by the tick. forgetVibeHome, as client uninstall --vibe
// and uninstall already did (deep-review finding 1: the undo loop called
// forgetVibe alone and left the queued sessions for the tick to send).
func TestSetupUndoVibeEmptiesItsBackfillQueue(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	withClock(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	store := vibeStoreIn(t, home)
	sid := filepath.Base(store)
	vibeHome := filepath.Join(home, ".vibe")
	wireVibeRecord(t, home)
	queueToolsBackfill(t, "--tools", "vibe")
	if b := backfillQueue(t, home); !slices.Contains(b.Sessions, store) {
		t.Fatalf("queued %+v, want the store %s", b, store)
	}
	// A setup record holding this Vibe home, as setup's vibe step leaves it.
	d := pathsOf(home)
	rec := &setup.Record{SchemaVersion: setup.RecordVersion, Undo: setup.Undo{VibeHomes: []string{vibeHome}}}
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "setup", "--undo", "--json"); code != output.OK {
		t.Fatalf("undo: exit %d %s %s", code, out, errOut)
	}
	st, _ := state.Load(d.StateFile())
	if st.Backfill != nil && slices.Contains(st.Backfill.Sessions, store) {
		t.Errorf("the store is still queued after setup --undo: %+v", st.Backfill)
	}
	if r, _ := setup.Load(d.SetupFile()); r != nil && slices.Contains(r.Undo.VibeHomes, vibeHome) {
		t.Errorf("the home is still in the setup record after setup --undo: %+v", r.Undo.VibeHomes)
	}
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || cursorFor(home, sid) {
		t.Errorf("jobs tick exit %d, sent the store: %s", code, out)
	}
}
