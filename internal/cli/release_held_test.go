package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/testtool"
)

// writeTurnIn writes session sid's transcript: one turn, text, that ran
// in directory dir at at (dir is not created: a container's, say).
func writeTurnIn(t *testing.T, home, sid, dir string, at time.Time, text string) {
	t.Helper()
	p := filepath.Join(home, ".claude", "projects", "-work", sid+".jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	line := `{"type":"user","uuid":"` + sid + `-u1","sessionId":"` + sid + `","cwd":"` + testtool.JSONPath(dir) +
		`","timestamp":"` + at.UTC().Format(time.RFC3339) + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Sessions that ran in directories this PC never had (a container sharing
// the Claude Code folder) are all held. --release-held --dir plans those
// of one directory, --all every one, saying nothing is deleted, and
// changes nothing, leaving out a session a failure names alone; answered,
// no backup is taken and nothing is deleted on
// the server, and the next tick sends their turns. Run again, nothing
// more goes.
func TestResendFailedReleasesHeldSessionsAtOnceDeletingNothing(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	dk := withBackupDocker(t)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	run(t, "jobs", "tick") // live retain begins
	ctr := filepath.Join(home, "container", "work")
	writeTurnIn(t, home, "c1", filepath.Join(ctr, "a"), time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC), "ALPHAWORK in the container")
	writeTurnIn(t, home, "c2", filepath.Join(ctr, "b", "src"), time.Date(2026, 10, 24, 9, 5, 0, 0, time.UTC), "BETAWORK in the container")
	writeTranscript(t, home, "failed", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
	before := retained.Load()
	run(t, "jobs", "tick")
	d := pathsOf(home)
	if m, err := retain.GoneHeld(d.State); err != nil || len(m) != 2 || retained.Load() != before+1 {
		t.Fatalf("not held: %v %v, %d sent", m, err, retained.Load()-before)
	}
	before = retained.Load()
	old := fakeOperations
	t.Cleanup(func() { fakeOperations = old })
	failedAt := time.Date(2026, 10, 24, 12, 5, 0, 0, time.UTC)
	fakeOperations = []string{failedRetainOp("failed", "conversation:failed", failedAt), failedRetainOp("completed", "note:x", failedAt.Add(10*time.Minute))}
	withClock(t, time.Date(2026, 10, 24, 12, 20, 0, 0, time.UTC))

	var env struct {
		Data resendFailedResult `json:"data"`
	}
	code, out, errOut := run(t, "retain", "resend-failed", "--plan", "--release-held", "--dir", filepath.Join(ctr, "b"), "--json")
	if err := json.Unmarshal([]byte(out), &env); code != output.OK || err != nil {
		t.Fatalf("plan under a directory: exit %d %v\n%s%s", code, err, out, errOut)
	}
	if p := env.Data.Plan; len(p.Resends) != 1 || p.Resends[0].Session != "c2" || !p.Resends[0].ReleaseOnly || len(p.Held) != 1 || p.Held[0].Session != "c1" || p.Held[0].Reason != retain.HeldNoneUnder {
		t.Errorf("plan under %s: %+v", filepath.Join(ctr, "b"), p)
	}
	code, out, errOut = run(t, "retain", "resend-failed", "--plan", "--release-held", "--all")
	if strings.Contains(out, "session failed") {
		t.Errorf("--all names a session a failure names alone:\n%s", out)
	}
	for _, sid := range []string{"c1", "c2"} {
		if !strings.Contains(out, "release session "+sid+": 1 held record(s) of removed directories to") {
			t.Errorf("plan of --all: exit %d, no %s\n%s%s", code, sid, out, errOut)
		}
	}
	if code != output.OK || !strings.Contains(out, "nothing is deleted on the server") {
		t.Errorf("plan of --all: exit %d\n%s%s", code, out, errOut)
	}
	if code, out, errOut := run(t, "retain", "resend-failed", "--release-held", "--all", "--json"); code != output.NeedsUser || !strings.Contains(out+errOut, "Nothing is deleted on the server") || !strings.Contains(out+errOut, "--release-held --all --answer resend=yes") {
		t.Errorf("unanswered: exit %d\n%s%s", code, out, errOut)
	}
	if m, _ := retain.ReleasedHeld(d.State); len(m) != 0 || retained.Load() != before {
		t.Fatalf("changed before the answer: released %v", m)
	}

	code, out, errOut = run(t, "retain", "resend-failed", "--release-held", "--all", "--answer", "resend=yes", "--json")
	if err := json.Unmarshal([]byte(out), &env); code != output.OK || err != nil || env.Data.Action != "done" || !slices.Equal(env.Data.Queued, []string{"c1", "c2"}) {
		t.Fatalf("answered: exit %d %v\n%s%s", code, err, out, errOut)
	}
	if env.Data.Backup != "" || len(dk.calls) != 0 || len(deletedDocs()) != 0 {
		t.Errorf("a release of turns never sent took a backup (%q, docker %q) or deleted %v", env.Data.Backup, dk.calls, deletedDocs())
	}
	if m, err := retain.GoneHeld(d.State); err != nil || len(m) != 0 {
		t.Errorf("still named as held: %v %v", m, err)
	}
	withClock(t, time.Date(2026, 10, 24, 12, 30, 0, 0, time.UTC))
	run(t, "jobs", "tick")
	if got := sessionRetains(t, home, "failed"); len(got) != 1 || len(deletedDocs()) != 0 {
		t.Errorf("the session a failure names alone was sent again: %v, deleted %v", got, deletedDocs())
	}
	for _, sid := range []string{"c1", "c2"} {
		if got := sessionRetains(t, home, sid); !slices.Contains(got, "ok") {
			t.Errorf("%s: its held turn did not go: %v", sid, got)
		}
	}
	sent := retained.Load()
	code, out, _ = run(t, "retain", "resend-failed", "--release-held", "--all", "--answer", "resend=yes")
	withClock(t, time.Date(2026, 10, 24, 13, 0, 0, 0, time.UTC))
	run(t, "jobs", "tick")
	if code != output.OK || !strings.Contains(out, "nothing to send again") || retained.Load() != sent || len(deletedDocs()) != 0 {
		t.Errorf("a second run: exit %d, %d sent\n%s", code, retained.Load()-sent, out)
	}
}

// --all and --dir go with --release-held; --all not with --session; --dir
// takes an absolute path. Nothing changes.
func TestResendFailedRefusesBadReleaseFlags(t *testing.T) {
	home := heldGoneSession(t)
	for name, args := range map[string][]string{
		"all alone":          {"--all"},
		"dir alone":          {"--dir", filepath.Join(home, "billing")},
		"all and session":    {"--release-held", "--all", "--session", "settled"},
		"a relative dir":     {"--release-held", "--dir", "billing"},
		"dir with dismiss":   {"--session", "settled", "--dismiss", "--dir", filepath.Join(home, "billing")},
		"all with a project": {"--project", "ledger", "--all"},
	} {
		if code, out, errOut := run(t, append([]string{"retain", "resend-failed", "--answer", "resend=yes"}, args...)...); code != output.Usage {
			t.Errorf("%s: exit %d\n%s%s", name, code, out, errOut)
		}
	}
	if m, _ := retain.ReleasedHeld(pathsOf(home).State); len(m) != 0 || len(deletedDocs()) != 0 {
		t.Errorf("changed: released %v, deleted %v", m, deletedDocs())
	}
}
