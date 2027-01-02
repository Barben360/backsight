package cli

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
)

func preparePreviewLostSession(t *testing.T) (string, int64) {
	t.Helper()
	home := devInstall(t, true)
	port := fakeHindsight(t)
	pointAt(t, home, port)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	run(t, "jobs", "tick")
	writeTranscript(t, home, "live", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") {
		t.Fatalf("first send: exit %d\n%s", code, out)
	}
	cl, err := hindsight.New("http://127.0.0.1:"+strconv.Itoa(port), "k", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.DeleteDocument(context.Background(), "claude-memory", "conversation:live"); err != nil {
		t.Fatal(err)
	}
	epochDoc = `{"epoch":"2","restored_at":"2026-10-24T10:30:00Z","backup_created_at":"2026-10-24T09:30:00Z"}`
	withClock(t, time.Date(2026, 10, 24, 11, 0, 0, 0, time.UTC))
	return home, retained.Load()
}

func assertPreviewScheduledHold(t *testing.T, home string, before int64) {
	t.Helper()
	code, out, errOut := run(t, "jobs", "tick")
	if !strings.Contains(out+errOut, "--allow-preview") || retained.Load() != before {
		t.Fatalf("scheduled reconcile: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
	if _, ok, _ := retain.LoadCursor(pathsOf(home).CursorsDir(), "live"); !ok {
		t.Fatal("the held reconcile dropped the cursor")
	}
}

func preparePreviewFoldLostSession(t *testing.T) (string, *foldBank, *backupDocker, int64) {
	t.Helper()
	home, b, dk := foldEnv(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	withClock(t, time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC))
	run(t, "jobs", "tick")
	writeTranscript(t, home, "live", time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") {
		t.Fatalf("first send: exit %d\n%s", code, out)
	}
	epochDoc = `{"epoch":"2","restored_at":"2026-12-10T10:30:00Z","backup_created_at":"2026-12-10T09:30:00Z"}`
	withClock(t, time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))
	return home, b, dk, retained.Load()
}

func TestReconcilePreviewFoldApproval(t *testing.T) {
	home, b, dk, before := preparePreviewFoldLostSession(t)
	assertPreviewScheduledHold(t, home, before)
	code, _, out := fold(t, "old", "--into", "new", "--allow-preview")
	if code != output.OK || len(b.patches) != 3 || len(dk.calls) == 0 {
		t.Errorf("manual fold could not approve the reconcile: exit %d, patches %v, backup calls %d\n%s", code, b.patches, len(dk.calls), out)
	}
}

func TestReconcilePreviewScheduledHoldAndManualApproval(t *testing.T) {
	home, before := preparePreviewLostSession(t)
	assertPreviewScheduledHold(t, home, before)
	code, out, errOut := run(t, "retain", "flush", "--session", "live", "--allow-preview")
	if code != output.OK || retained.Load() != before+1 {
		t.Errorf("manual approval: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
}

func TestReconcilePreviewResendFailedApproval(t *testing.T) {
	home, before := preparePreviewLostSession(t)
	assertPreviewScheduledHold(t, home, before)
	code, out, errOut := run(t, "retain", "resend-failed", "--answer", "resend=yes", "--allow-preview")
	if code != output.OK {
		t.Fatalf("manual resend-failed could not approve the reconcile: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = run(t, "jobs", "tick")
	if code != output.OK || retained.Load() != before+1 {
		t.Errorf("the approved resend: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
}

func TestReconcilePreviewReattributeApproval(t *testing.T) {
	home, before := preparePreviewLostSession(t)
	assertPreviewScheduledHold(t, home, before)
	code, out, errOut := run(t, "retain", "reattribute", "--allow-preview")
	if code != output.OK {
		t.Fatalf("manual reattribute could not approve the reconcile: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = run(t, "jobs", "tick")
	if code != output.OK || retained.Load() != before+1 {
		t.Errorf("the approved resend: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
}
