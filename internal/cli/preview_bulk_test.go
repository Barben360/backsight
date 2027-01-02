package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
)

func TestReattributePreviewRequiresFlag(t *testing.T) {
	home, dk := reattributeEnv(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, _, errOut := run(t, "retain", "reattribute")
	if code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") || len(docPatches) != 0 || len(dk.calls) != 0 {
		t.Fatalf("refusal: exit %d, patches %v, backup %q\n%s", code, docPatches, dk.calls, errOut)
	}
	code, out, errOut := run(t, "retain", "reattribute", "--allow-preview")
	if code != output.OK || len(docPatches) != 1 {
		t.Errorf("allowed: exit %d, patches %v\n%s\n%s", code, docPatches, out, errOut)
	}
}

func previewFailedResendEnv(t *testing.T) (string, *backupDocker) {
	t.Helper()
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	dk := withBackupDocker(t)
	if err := os.MkdirAll(filepath.Join(home, "billing"), 0o700); err != nil {
		t.Fatal(err)
	}
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	run(t, "jobs", "tick")
	writeTranscript(t, home, "settled", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") {
		t.Fatalf("first send: exit %d\n%s", code, out)
	}
	old := fakeOperations
	t.Cleanup(func() { fakeOperations = old })
	failedAt := time.Date(2026, 10, 24, 10, 5, 0, 0, time.UTC)
	fakeOperations = []string{failedRetainOp("failed", "conversation:settled", failedAt), failedRetainOp("completed", "note:x", failedAt.Add(10*time.Minute))}
	withClock(t, time.Date(2026, 10, 24, 10, 30, 0, 0, time.UTC))
	return home, dk
}

func TestResendFailedPreviewRequiresFlag(t *testing.T) {
	_, dk := previewFailedResendEnv(t)
	code, _, errOut := run(t, "retain", "resend-failed", "--answer", "resend=yes")
	if code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") || len(deletedDocs()) != 0 || len(dk.calls) != 0 {
		t.Fatalf("refusal: exit %d, deleted %v, backup %q\n%s", code, deletedDocs(), dk.calls, errOut)
	}
	code, out, errOut := run(t, "retain", "resend-failed", "--answer", "resend=yes", "--allow-preview")
	if code != output.OK || len(deletedDocs()) != 1 {
		t.Errorf("allowed: exit %d, deleted %v\n%s\n%s", code, deletedDocs(), out, errOut)
	}
}

func TestProjectsFoldPreviewRequiresFlag(t *testing.T) {
	home, b, dk := foldEnv(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.NeedsUser || env.Error == nil || !strings.Contains(env.Error.Resume, "--allow-preview") ||
		len(b.patches) != 0 || len(dk.calls) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Fatalf("refusal: exit %d, patches %v, backup %q, aliases %v\n%s", code, b.patches, dk.calls, aliasesOf(t, home), out)
	}
	code, _, out = fold(t, "old", "--into", "new", "--allow-preview")
	if code != output.OK || len(b.patches) != 3 {
		t.Errorf("allowed: exit %d, patches %v\n%s", code, b.patches, out)
	}
}

func TestProjectsFoldUndoRejectsPreviewFlag(t *testing.T) {
	home := devInstall(t, true)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, _, errOut := run(t, "projects", "fold", "--undo", "old", "--allow-preview")
	if code != output.Usage || !strings.Contains(errOut, "--undo moves nothing") {
		t.Errorf("exit %d, want the no-op undo refusal:\n%s", code, errOut)
	}
}

func TestMaintainReattributeHoldsPreviewWork(t *testing.T) {
	home, _ := reattributeEnv(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, out, errOut := run(t, "jobs", "maintain")
	if code != output.OK || !strings.Contains(out, "--allow-preview") || len(docPatches) != 0 {
		t.Fatalf("daily reattribute: exit %d, patches %v\n%s\n%s", code, docPatches, out, errOut)
	}
	st, ok, _ := retain.LoadReattributionStatus(pathsOf(home).State)
	if !ok || !strings.Contains(st.Skipped, "--allow-preview") {
		t.Errorf("doctor status: %+v, %v", st, ok)
	}
	code, out, errOut = run(t, "retain", "reattribute", "--allow-preview")
	if code != output.OK || len(docPatches) != 1 {
		t.Errorf("manual remedy: exit %d, patches %v\n%s\n%s", code, docPatches, out, errOut)
	}
}

func TestPurgeAgainPreviewRequiresFlag(t *testing.T) {
	home := devInstall(t, true)
	rs := withRecreated(t, home)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, out, errOut := run(t, "retain", "purge-again", "--json")
	if code != output.NeedsUser || !strings.Contains(out+errOut, "--allow-preview") || !strings.Contains(out, `"action": "needs_consent"`) {
		t.Fatalf("refusal: exit %d\n%s\n%s", code, out, errOut)
	}
	if exists, _ := rs.state(); !exists {
		t.Fatal("refusal deleted the recreated document")
	}
	code, out, errOut = run(t, "retain", "purge-again", "--allow-preview")
	if code != output.OK || !strings.Contains(out, "purged again: 1 document(s): conversation:s9") {
		t.Errorf("allowed: exit %d\n%s\n%s", code, out, errOut)
	}
	if _, deleted := rs.state(); deleted != 1 {
		t.Errorf("allowed purge deleted %d documents", deleted)
	}
}

func TestPurgeGuardsHoldPreviewWork(t *testing.T) {
	for _, command := range []string{"tick", "maintain"} {
		t.Run(command, func(t *testing.T) {
			home := devInstall(t, true)
			rs := withRecreated(t, home)
			if command == "maintain" {
				configWith(t, home, "\n[backup]\nenabled = false\n")
			}
			useMistral5Preview(t, home, "mistral-5-flash", true)
			code, out, errOut := run(t, "jobs", command)
			if code != output.OK || !strings.Contains(out, "waiting") {
				t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
			}
			if exists, _ := rs.state(); !exists {
				t.Fatal("unattended guard deleted the recreated document")
			}
			st, err := state.Load(pathsOf(home).StateFile())
			if err != nil {
				t.Fatal(err)
			}
			if st.PurgeGuard == nil || len(st.PurgeGuard.Waiting) != 1 || !strings.Contains(st.PurgeGuard.Waiting[0].Why, "--allow-preview") {
				t.Errorf("waiting record: %+v", st.PurgeGuard)
			}
		})
	}
}
