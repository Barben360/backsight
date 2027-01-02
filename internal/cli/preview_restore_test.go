package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
)

func TestRestorePreviewRequiresFlagBeforeStaging(t *testing.T) {
	home, archive, dk, port := restoreSetup(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	d := pathsOf(home)
	sentinel := filepath.Join(d.State, "staging", "sentinel")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dk.calls = nil
	before := backupsIn(home)
	code, out, errOut := run(t, "restore", archive)
	if code != output.NeedsUser || !strings.Contains(out+errOut, "--allow-preview") {
		t.Fatalf("refusal: exit %d\n%s\n%s", code, out, errOut)
	}
	if raw, err := os.ReadFile(sentinel); err != nil || string(raw) != "keep" {
		t.Errorf("refusal touched archive staging: %q, %v", raw, err)
	}
	if dk.rows != 25 || !dk.running || len(backupsIn(home)) != len(before) || epochOf(t, port).Epoch != 0 {
		t.Errorf("refusal changed the server: rows %d running %v backups %v epoch %+v", dk.rows, dk.running, backupsIn(home), epochOf(t, port))
	}
	for _, call := range dk.calls {
		if strings.Contains(call, "stop") || strings.Contains(call, "dropdb") || strings.Contains(call, "pg_dump") {
			t.Errorf("refusal acted before consent: %q", call)
		}
	}
	code, out, errOut = run(t, "restore", archive, "--allow-preview")
	if code != output.OK || dk.rows != 10 || epochOf(t, port).Epoch != 1 {
		t.Errorf("allowed restore: exit %d, rows %d, epoch %+v\n%s\n%s", code, dk.rows, epochOf(t, port), out, errOut)
	}
}

func TestRestorePreviewPlanAndUpdateRollbackAreExempt(t *testing.T) {
	t.Run("plan", func(t *testing.T) {
		home, archive, dk, port := restoreSetup(t)
		useMistral5Preview(t, home, "mistral-5-flash", true)
		if code, out, errOut := run(t, "restore", archive, "--plan"); code != output.OK || dk.rows != 25 || epochOf(t, port).Epoch != 0 {
			t.Errorf("plan: exit %d, rows %d, epoch %+v\n%s\n%s", code, dk.rows, epochOf(t, port), out, errOut)
		}
	})
	t.Run("update-owned rollback", func(t *testing.T) {
		home, archive, _, port := restoreSetup(t)
		useMistral5Preview(t, home, "mistral-5-flash", true)
		d := pathsOf(home)
		owner := state.Owner{PID: os.Getpid(), Command: "update apply", Since: time.Now().UTC().Truncate(time.Second)}
		raw, _ := json.Marshal(owner)
		if err := os.WriteFile(d.MaintenanceLock(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		updateLock = &owner
		t.Cleanup(func() { updateLock = nil })
		if code, out, errOut := run(t, "restore", archive, "--no-safety", "--non-interactive"); code != output.OK || epochOf(t, port).Epoch != 1 {
			t.Errorf("update rollback: exit %d, epoch %+v\n%s\n%s", code, epochOf(t, port), out, errOut)
		}
	})
}

func TestServerStartResumePurgePreviewRequiresFreshFlag(t *testing.T) {
	home, _, dk, port := restoreSetup(t)
	d := pathsOf(home)
	pointAt(t, home, proxyHindsight(t, port, func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/claude-memory-control/documents/"+retain.TombstonesDocument) {
			http.Error(w, "boom", http.StatusInternalServerError)
			return true
		}
		return false
	}))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	if code, out, _ := run(t, "server", "render"); code != output.OK {
		t.Fatalf("render %d %s", code, out)
	}
	if err := state.WriteRestoreMarker(d, state.RestoreMarker{Command: "restore", Safety: "/b/s.age", Archive: "/b/a.age",
		Step: state.PurgeStep, PurgeBanks: []string{"claude-memory"}}); err != nil {
		t.Fatal(err)
	}
	dk.calls = nil
	code, out, errOut := run(t, "server", "start")
	if code != output.NeedsUser || !strings.Contains(out+errOut, "--allow-preview") {
		t.Fatalf("resume refusal: exit %d\n%s\n%s", code, out, errOut)
	}
	if m, _ := state.ReadRestoreMarker(d); m == nil || m.Step != state.PurgeStep {
		t.Errorf("refusal changed the marker: %+v", m)
	}
	if len(dk.calls) != 0 {
		t.Errorf("refusal rendered or started the server: %q", dk.calls)
	}
	code, out, errOut = run(t, "server", "start", "--allow-preview")
	if code != output.Blocked || !strings.Contains(out+errOut, "cannot read the purge tombstones") || strings.Contains(out+errOut, "--allow-preview") {
		t.Errorf("allowed resume did not reach the existing purge read: exit %d\n%s\n%s", code, out, errOut)
	}
}
