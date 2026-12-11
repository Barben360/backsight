package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/testtool"
)

// failedRetainOp is a retain the fake lists with status at time at.
func failedRetainOp(status, doc string, at time.Time) string {
	ts := at.UTC().Format(time.RFC3339)
	return `{"id":"op-` + status + `","operation_type":"retain","status":"` + status + `","document_id":"` + doc + `","created_at":"` + ts + `","updated_at":"` + ts + `"}`
}

// A session whose retain failed on the server (a rejected key) is sent
// again whole (issue 149): --plan shows it and changes nothing; without
// resend=yes nothing changes; while extraction still fails it refuses;
// answered, a verified backup comes first, its document is deleted and
// the next tick sends it again; a second run finds nothing to do.
func TestResendFailedSendsAFailedSessionAgainWhole(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	dk := withBackupDocker(t)
	_ = os.MkdirAll(filepath.Join(home, "billing"), 0o700)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	run(t, "jobs", "tick") // first tick: retain_since = 08:00
	writeTranscript(t, home, "settled", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") {
		t.Fatalf("first send: exit %d\n%s", code, out)
	}
	old := fakeOperations
	t.Cleanup(func() { fakeOperations = old })
	failedAt := time.Date(2026, 10, 24, 10, 5, 0, 0, time.UTC)
	fakeOperations = []string{failedRetainOp("failed", "conversation:settled", failedAt), failedRetainOp("completed", "note:x", failedAt.Add(-time.Minute))}
	withClock(t, time.Date(2026, 10, 24, 10, 30, 0, 0, time.UTC))

	code, out, errOut := run(t, "retain", "resend-failed", "--plan", "--json")
	var env struct {
		Data resendFailedResult `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); code != output.OK || err != nil || env.Data.Action != "planned" || env.Data.FailedRetains != 1 ||
		len(env.Data.Plan.Resends) != 1 || env.Data.Plan.Resends[0].Session != "settled" || env.Data.Note == "" {
		t.Fatalf("plan: exit %d %v\n%s%s", code, err, out, errOut)
	}
	// still failing: refused, nothing changed
	if code, out, errOut := run(t, "retain", "resend-failed", "--answer", "resend=yes"); code != output.Blocked || !strings.Contains(errOut, "latest extraction failed") || strings.Contains(out, "nothing to send again") {
		t.Errorf("while failing: exit %d\n%s%s", code, out, errOut)
	}
	fakeOperations[1] = failedRetainOp("completed", "note:x", failedAt.Add(10*time.Minute)) // the key fixed
	if code, out, errOut := run(t, "retain", "resend-failed"); code != output.NeedsUser || !strings.Contains(out+errOut, "resend=yes") {
		t.Errorf("unanswered: exit %d\n%s%s", code, out, errOut)
	}
	if len(deletedDocs()) != 0 || len(dk.calls) != 0 {
		t.Fatalf("changed before the answer: deleted %v, docker %q", deletedDocs(), dk.calls)
	}
	code, out, errOut = run(t, "retain", "resend-failed", "--answer", "resend=yes")
	if code != output.OK || !strings.Contains(out, "sent again session settled") || !strings.Contains(out, "verified backup") || len(deletedDocs()) != 1 {
		t.Fatalf("answered: exit %d, deleted %v\n%s%s", code, deletedDocs(), out, errOut)
	}
	before := retained.Load()
	withClock(t, time.Date(2026, 10, 24, 10, 45, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") || retained.Load() != before+1 {
		t.Fatalf("the tick after: exit %d, %d retained\n%s", code, retained.Load()-before, out)
	}
	if code, out, _ := run(t, "retain", "resend-failed", "--answer", "resend=yes"); code != output.OK || !strings.Contains(out, "nothing to send again") || !strings.Contains(out, "1 already sent again") || len(deletedDocs()) != 1 {
		t.Errorf("a second run: exit %d, deleted %v\n%s", code, deletedDocs(), out)
	}
}

// Retains still queued on the server: nothing can be sent again yet, but
// --plan still lists the sessions and what it would leave alone, and
// exits saying why it cannot go on; a run that would send refuses with
// nothing changed.
func TestResendFailedPlansWhileRetainsAreQueued(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withBackupDocker(t)
	_ = os.MkdirAll(filepath.Join(home, "billing"), 0o700)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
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
	processing.Store(4)

	code, out, errOut := run(t, "retain", "resend-failed", "--plan")
	if code != output.Blocked || !strings.Contains(out, "send again session settled") || !strings.Contains(errOut, "4 operation(s) still queued") {
		t.Errorf("plan while queued: exit %d\n%s%s", code, out, errOut)
	}
	code, out, _ = run(t, "retain", "resend-failed", "--plan", "--json")
	var env struct {
		Data  resendFailedResult `json:"data"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &env); code != output.Blocked || err != nil || env.Data.Action != "planned" || len(env.Data.Plan.Resends) != 1 || !strings.Contains(env.Error.Message, "still queued") {
		t.Errorf("plan while queued, json: exit %d %v\n%s", code, err, out)
	}
	if code, out, errOut := run(t, "retain", "resend-failed", "--answer", "resend=yes"); code != output.Blocked || !strings.Contains(errOut, "nothing was changed") || len(deletedDocs()) != 0 {
		t.Errorf("a run while queued: exit %d, deleted %v\n%s%s", code, deletedDocs(), out, errOut)
	}
}

// The text says how many records of a session come from a removed
// directory, and a reason is printed without control characters.
func TestResendFailedTextSaysWhatComesFromARemovedDirectory(t *testing.T) {
	r := resendFailedResult{Action: "planned", Plan: retain.FailedPlan{
		Resends: []retain.Resend{{Session: "s1", Records: 5, Gone: 2, Projects: []string{"billing"}}},
		Held:    []retain.HeldSession{{Session: "s2", Reason: retain.HeldGone + ": /w/fix\x1b[2J (no record of the project its turns were filed under)"}},
	}}
	text := resendFailedText(r)
	if !strings.Contains(text, "2 of them from removed directories") {
		t.Errorf("no word of the removed directory's records:\n%s", text)
	}
	if strings.ContainsRune(text, '\x1b') || !strings.Contains(text, "left alone: session s2 (directory gone: /w/fix") {
		t.Errorf("reason:\n%q", text)
	}
}

func TestResendFailedRefusesBadInput(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	for _, args := range [][]string{{"--answer", "resend=maybe"}, {"--answer", "confirm=yes"}, {"--since", "yesterday"}} {
		if code, out, _ := run(t, append([]string{"retain", "resend-failed"}, args...)...); code != output.Usage {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
}

// heldGoneSession: session "settled" sent from home/billing, a directory
// removed since with this PC's record of where its turns went, then its
// retain failed on the server and extraction works again: resend-failed
// leaves it alone, the directory gone.
func heldGoneSession(t *testing.T) (home string) {
	t.Helper()
	home = devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withBackupDocker(t)
	_ = os.MkdirAll(filepath.Join(home, "billing"), 0o700)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	run(t, "jobs", "tick")
	writeTranscript(t, home, "settled", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC))
	if code, out, _ := run(t, "jobs", "tick"); code != output.OK || !strings.Contains(out, "sent:1") {
		t.Fatalf("first send: exit %d\n%s", code, out)
	}
	for _, dir := range []string{filepath.Join(home, "billing"), pathsOf(home).AttributionDir()} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	old := fakeOperations
	t.Cleanup(func() { fakeOperations = old })
	failedAt := time.Date(2026, 10, 24, 10, 5, 0, 0, time.UTC)
	fakeOperations = []string{failedRetainOp("failed", "conversation:settled", failedAt), failedRetainOp("completed", "note:x", failedAt.Add(10*time.Minute))}
	withClock(t, time.Date(2026, 10, 24, 10, 30, 0, 0, time.UTC))
	return home
}

// A session left alone for a removed directory goes with --project, its
// turns under the project named (issue 403): the plan says so and records
// nothing; applied, the name is recorded for the flush that sends it
// again, and the session counts as sent again.
func TestResendFailedSendsAHeldSessionUnderTheProjectNamed(t *testing.T) {
	home := heldGoneSession(t)
	d := pathsOf(home)
	code, out, _ := run(t, "retain", "resend-failed", "--plan")
	if code != output.OK || !strings.Contains(out, "left alone: session settled (directory gone") || !strings.Contains(out, "--session <id> --release-held sends them under today's rules (--release-held --all: every session held, --dir <path>: the turns of that directory); --session <id> --project <name>") {
		t.Fatalf("held: exit %d\n%s", code, out)
	}
	code, out, errOut := run(t, "retain", "resend-failed", "--plan", "--session", "settled", "--project", "ledger")
	if code != output.OK || !strings.Contains(out, "send again session settled: 1 record(s) to ledger") || strings.Contains(out, "left alone") {
		t.Fatalf("plan with --project: exit %d\n%s%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(d.State, "gone-projects.json")); !os.IsNotExist(err) || len(deletedDocs()) != 0 {
		t.Fatalf("--plan changed something: %v, deleted %v", err, deletedDocs())
	}
	code, out, errOut = run(t, "retain", "resend-failed", "--session", "settled", "--project", "ledger", "--answer", "resend=yes")
	if code != output.OK || !strings.Contains(out, "sent again session settled: 1 record(s) to ledger") || len(deletedDocs()) != 1 {
		t.Fatalf("applied: exit %d, deleted %v\n%s%s", code, deletedDocs(), out, errOut)
	}
	if m, err := retain.GoneProjects(d.State); err != nil || !reflect.DeepEqual(m["settled"], map[string]string{filepath.Join(home, "billing"): "ledger"}) {
		t.Errorf("name recorded: %v %v", m, err)
	}
	if m, err := retain.FailedResends(d.State); err != nil || m["settled"].IsZero() {
		t.Errorf("not recorded as sent again: %v %v", m, err)
	}
	// --forget-project removes the name: --plan says so and keeps it
	if code, out, _ := run(t, "retain", "resend-failed", "--session", "settled", "--forget-project", "--plan"); code != output.OK || !strings.Contains(out, "forget the projects named for session settled") {
		t.Errorf("forget plan: exit %d\n%s", code, out)
	}
	if m, _ := retain.GoneProjects(d.State); len(m) != 1 {
		t.Errorf("--plan forgot: %v", m)
	}
	if code, out, _ := run(t, "retain", "resend-failed", "--session", "settled", "--forget-project"); code != output.OK || !strings.Contains(out, "forgot the projects named for session settled") {
		t.Errorf("forget: exit %d\n%s", code, out)
	}
	if m, err := retain.GoneProjects(d.State); err != nil || len(m) != 0 {
		t.Errorf("not forgotten: %v %v", m, err)
	}
}

// A re-send that fails after its first change (a document the server
// would not delete) keeps the projects named, on top of an earlier name:
// the next flush resyncs the session and must still file and keep out
// as planned.
func TestResendFailedKeepsTheNamesOfAResendFailedPartWay(t *testing.T) {
	home := heldGoneSession(t)
	d := pathsOf(home)
	earlier := map[string]string{"/w/earlier": "kept"}
	if err := retain.SetGoneProjects(d.State, "settled", earlier); err != nil {
		t.Fatal(err)
	}
	docDeleteFails.Store(true)
	t.Cleanup(func() { docDeleteFails.Store(false) })
	code, out, errOut := run(t, "retain", "resend-failed", "--session", "settled", "--project", "ledger", "--answer", "resend=yes")
	if code != output.Partial {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	want := map[string]string{"/w/earlier": "kept", filepath.Join(home, "billing"): "ledger"}
	if m, err := retain.GoneProjects(d.State); err != nil || !reflect.DeepEqual(m["settled"], want) {
		t.Errorf("record after a re-send failed part-way: %v %v", m, err)
	}
}

// --session takes a unique prefix of 8 characters or more of a session
// id, as doctor shows it, or a whole id however short; a shorter prefix,
// or one several sessions share, is refused, naming them.
func TestResendFailedTakesASessionPrefix(t *testing.T) {
	heldGoneSession(t)
	at := time.Date(2026, 10, 24, 10, 6, 0, 0, time.UTC)
	fakeOperations = append(fakeOperations, failedRetainOp("failed", "conversation:0123abcd-1111", at))
	cases := []struct {
		session string
		code    int
		says    string
	}{
		{"0123abcd", output.OK, "dismiss session 0123abcd-1111"},
		{"settled", output.OK, "dismiss session settled"},
		{"0123abc", output.Usage, "at least its first 8 characters"},
		{"sett", output.Usage, "at least its first 8 characters"},
	}
	for _, c := range cases {
		code, out, errOut := run(t, "retain", "resend-failed", "--plan", "--session", c.session, "--dismiss")
		if code != c.code || !strings.Contains(out+errOut, c.says) {
			t.Errorf("--session %s: exit %d\n%s%s", c.session, code, out, errOut)
		}
	}
	fakeOperations = append(fakeOperations, failedRetainOp("failed", "conversation:0123abcd-2222", at))
	if code, _, errOut := run(t, "retain", "resend-failed", "--plan", "--session", "0123abcd", "--dismiss"); code != output.Usage || !strings.Contains(errOut, "0123abcd-1111, 0123abcd-2222") {
		t.Errorf("ambiguous: exit %d\n%s", code, errOut)
	}
}

// --dismiss stops naming a session, sending nothing: --plan says what it
// would dismiss and records nothing; run, the session is no longer
// planned, until a later failure names it again.
func TestResendFailedDismissesASession(t *testing.T) {
	home := heldGoneSession(t)
	d := pathsOf(home)
	code, out, _ := run(t, "retain", "resend-failed", "--plan", "--session", "settled", "--dismiss")
	if code != output.OK || !strings.Contains(out, "dismiss session settled") {
		t.Fatalf("plan: exit %d\n%s", code, out)
	}
	if m, err := retain.DismissedFailures(d.State); err != nil || len(m) != 0 {
		t.Fatalf("--plan recorded %v %v", m, err)
	}
	code, out, _ = run(t, "retain", "resend-failed", "--session", "settled", "--dismiss", "--json")
	var env struct {
		Data resendFailedResult `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); code != output.OK || err != nil || env.Data.Action != "dismissed" || len(env.Data.Dismissed) != 1 || len(deletedDocs()) != 0 {
		t.Fatalf("dismiss: exit %d %v, deleted %v\n%s", code, err, deletedDocs(), out)
	}
	code, out, _ = run(t, "retain", "resend-failed", "--plan")
	if code != output.OK || !strings.Contains(out, "1 dismissed") || strings.Contains(out, "left alone") {
		t.Errorf("after: exit %d\n%s", code, out)
	}
	fakeOperations = append(fakeOperations, failedRetainOp("failed", "conversation:settled", time.Date(2026, 10, 24, 11, 0, 0, 0, time.UTC)))
	withClock(t, time.Date(2026, 10, 24, 11, 30, 0, 0, time.UTC))
	if code, out, _ := run(t, "retain", "resend-failed", "--plan"); code != output.OK || !strings.Contains(out, "left alone: session settled") {
		t.Errorf("failed again: exit %d\n%s", code, out)
	}
}

// A session a resync held back for a removed directory's turns (issue
// 448) is named like a failed one, with no failure: --plan lists it, left
// alone for that directory, and --session takes it, to dismiss it (or
// name a project). Before it is held, --session refuses it.
func TestResendFailedNamesASessionAResyncHeldBack(t *testing.T) {
	home := heldGoneSession(t)
	fakeOperations = nil
	d := pathsOf(home)
	if code, _, errOut := run(t, "retain", "resend-failed", "--plan", "--session", "settled", "--dismiss"); code != output.Usage || !strings.Contains(errOut, "--session settled") {
		t.Fatalf("not held yet: exit %d\n%s", code, errOut)
	}
	if err := retain.RecordGoneHeld(d.State, "settled", time.Date(2026, 10, 24, 10, 20, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	code, out, _ := run(t, "retain", "resend-failed", "--plan")
	if code != output.OK || !strings.Contains(out, "0 failed retain(s) on the server, 0 part(s) given up on this PC, 1 session(s) whose turns of a removed directory were held back; 1 session(s) named") ||
		!strings.Contains(out, "left alone: session settled (directory gone") {
		t.Fatalf("plan: exit %d\n%s", code, out)
	}
	if code, out, _ := run(t, "retain", "resend-failed", "--session", "settled", "--dismiss"); code != output.OK || !strings.Contains(out, "dismissed session settled") {
		t.Fatalf("dismiss: exit %d\n%s", code, out)
	}
	// dismissed, it is no longer recorded as held
	if m, err := retain.GoneHeld(d.State); err != nil || len(m) != 0 {
		t.Errorf("still recorded as held: %v %v", m, err)
	}
	if code, out, _ := run(t, "retain", "resend-failed", "--plan"); code != output.OK || !strings.Contains(out, "0 session(s) named") || strings.Contains(out, "left alone") {
		t.Errorf("after: exit %d\n%s", code, out)
	}
}

// A session held back for a removed directory's turns goes with
// --release-held, those turns under today's rules: the plan says so and
// records nothing; applied, the release is recorded for the flush that
// sends it again, and the session is no longer named as held. Refused,
// nothing changed, while the turns' project is kept out of memory.
func TestResendFailedReleasesAHeldSession(t *testing.T) {
	home := heldGoneSession(t)
	d := pathsOf(home)
	// nothing on this PC says its turn was sent: a resync holds it
	if err := os.RemoveAll(d.SentIndexDir()); err != nil {
		t.Fatal(err)
	}
	if err := retain.RecordGoneHeld(d.State, "settled", time.Date(2026, 10, 24, 10, 20, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	cfg := d.ConfigFile()
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// another directory named billing, excluded: the project is kept out
	other := filepath.Join(home, "elsewhere", "billing")
	_ = os.MkdirAll(other, 0o700)
	if err := os.WriteFile(cfg, []byte(string(raw)+"\n[privacy]\nexclude_paths = ["+testtool.TOMLStr(other)+"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"--plan"}, {"--answer", "resend=yes"}} {
		code, out, errOut := run(t, append([]string{"retain", "resend-failed", "--session", "settled", "--release-held"}, args...)...)
		if code != output.Usage || !strings.Contains(errOut, "kept out of memory") {
			t.Errorf("%v, kept out today: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	if m, _ := retain.ReleasedHeld(d.State); len(m) != 0 || len(deletedDocs()) != 0 {
		t.Fatalf("a refused release changed: %v, deleted %v", m, deletedDocs())
	}
	if err := os.WriteFile(cfg, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, "retain", "resend-failed", "--plan", "--session", "settled", "--release-held")
	if code != output.OK || !strings.Contains(out, "send again session settled: 1 record(s) to billing") || strings.Contains(out, "left alone") {
		t.Fatalf("plan: exit %d\n%s%s", code, out, errOut)
	}
	if m, _ := retain.ReleasedHeld(d.State); len(m) != 0 {
		t.Fatalf("--plan recorded a release: %v", m)
	}
	code, out, errOut = run(t, "retain", "resend-failed", "--session", "settled", "--release-held", "--answer", "resend=yes")
	if code != output.OK || !strings.Contains(out, "sent again session settled: 1 record(s) to billing") || len(deletedDocs()) != 1 {
		t.Fatalf("applied: exit %d, deleted %v\n%s%s", code, deletedDocs(), out, errOut)
	}
	if m, err := retain.ReleasedHeld(d.State); err != nil || len(m["settled"]) != 1 {
		t.Errorf("release not recorded: %v %v", m, err)
	}
	if m, err := retain.GoneHeld(d.State); err != nil || len(m) != 0 {
		t.Errorf("still named as held: %v %v", m, err)
	}
}

// --project and --dismiss need --session, which must name a session a
// failure names; a project kept out of memory is refused; nothing changes.
func TestResendFailedRefusesBadSessionFlags(t *testing.T) {
	home := heldGoneSession(t)
	put := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]struct {
		args []string
		code int
	}{
		"project alone":       {[]string{"--project", "ledger"}, output.Usage},
		"dismiss alone":       {[]string{"--dismiss"}, output.Usage},
		"both":                {[]string{"--session", "settled", "--project", "ledger", "--dismiss"}, output.Usage},
		"forget and dismiss":  {[]string{"--session", "settled", "--forget-project", "--dismiss"}, output.Usage},
		"forget alone":        {[]string{"--forget-project"}, output.Usage},
		"release alone":       {[]string{"--release-held"}, output.Usage},
		"release and project": {[]string{"--session", "settled", "--release-held", "--project", "ledger"}, output.Usage},
		"dismiss and answer":  {[]string{"--session", "settled", "--dismiss", "--answer", "resend=yes"}, output.Usage},
		"control in project":  {[]string{"--session", "settled", "--project", "led\x1bger"}, output.Usage},
		"not a session":       {[]string{"--session", "../x", "--dismiss"}, output.Usage},
		"a session not named": {[]string{"--session", "other", "--dismiss"}, output.Usage},
		"kept-out project":    {[]string{"--session", "settled", "--project", "secret", "--answer", "resend=yes"}, output.Blocked},
		"an excluded parent":  {[]string{"--session", "settled", "--project", "acme", "--answer", "resend=yes"}, output.Blocked},
		"retain = false":      {[]string{"--session", "settled", "--project", "vault", "--answer", "resend=yes"}, output.Blocked},
	}
	cfg := pathsOf(home).ConfigFile()
	raw, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(home, "secret")
	_ = os.MkdirAll(secret, 0o700)
	recordRoot(t, home, "s9", "vault", putDir(t, filepath.Join(home, "src", "vault"), "retain = false\n"))
	recordRoot(t, home, "s8", "acme", putDir(t, filepath.Join(secret, "acme"), ""))
	put(cfg, string(raw)+"\n[privacy]\nexclude_paths = ["+testtool.TOMLStr(secret)+"]\n")
	for name, c := range cases {
		code, out, errOut := run(t, append([]string{"retain", "resend-failed"}, c.args...)...)
		if code != c.code {
			t.Errorf("%s: exit %d, want %d\n%s%s", name, code, c.code, out, errOut)
		}
	}
	if m, _ := retain.DismissedFailures(pathsOf(home).State); len(m) != 0 || len(deletedDocs()) != 0 {
		t.Errorf("changed: dismissed %v, deleted %v", m, deletedDocs())
	}
}
