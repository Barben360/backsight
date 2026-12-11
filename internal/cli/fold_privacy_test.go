package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/attribution"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/testtool"
)

// foldedOut is the config of project billing folded into vault, with
// exclude as privacy.exclude_paths.
func foldedOut(exclude ...string) string {
	quoted := make([]string, len(exclude))
	for i, e := range exclude {
		quoted[i] = testtool.TOMLStr(e)
	}
	return "[projects]\naliases = { \"billing\" = \"vault\" }\n[privacy]\nexclude_paths = [" + strings.Join(quoted, ", ") + "]"
}

func mkdir(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(parts...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// recordWork records, as a flush does, a turn whose work was in project
// vault's checkout root.
func recordWork(t *testing.T, home, root string) {
	t.Helper()
	raw, err := json.Marshal(retain.TurnEntry{Session: "w1", Turn: "u1", At: time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC), Base: "vault", Applied: "vault",
		Votes: attribution.Votes{Explicit: []attribution.Count{{Project: "vault", N: 3}}, Roots: map[string]string{"vault": root}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mkdir(t, pathsOf(home).AttributionDir(), "w1"), "main.jsonl"), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// No hook resolves the excluded directories, nor the alias's target, for
// the aliases: none runs git there. A hook runs git for the session's own
// directory, which shows the fake git is the one run.
func TestNoHookRunsGitForTheAliases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands for git")
	}
	home := hookHome(t)
	gitRepo(t, filepath.Join(home, "billing"), "git@github.com:me/billing.git")
	vault, other := filepath.Join(home, "src", "vault"), filepath.Join(home, "src", "excluded")
	gitRepo(t, vault, "git@github.com:me/vault.git")
	gitRepo(t, other, "git@github.com:me/excluded.git")
	appendConfig(t, home, foldedOut(vault, other))
	recordWork(t, home, vault)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "git.log")
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\nexec '"+real+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	recallAnswer = "[]"
	startCtx(t, home, "s1", "startup")
	prompt(t, home, "s1", longPrompt)
	failure(t, home, "s1", "Bash", "Exit code 1\nError: the provisioning file is invalid", nil)
	subagentStop(t, home, "s1", "ag1", "", false)
	cwd := filepath.Join(home, "billing")
	stopHook(t, "stop", map[string]any{"session_id": "s1", "cwd": cwd, "transcript_path": filepath.Join(home, "none.jsonl")})
	stopHook(t, "session-end", map[string]any{"session_id": "s1", "cwd": cwd, "reason": "exit"})
	raw, _ := os.ReadFile(log)
	calls := string(raw)
	if !strings.Contains(calls, "-C "+cwd+" ") {
		t.Fatalf("the fake git was not run: %q", calls)
	}
	if strings.Contains(calls, vault) || strings.Contains(calls, other) {
		t.Errorf("a hook ran git in an excluded directory:\n%s", calls)
	}
}

// What keeps the project folded into out of memory on this PC keeps what
// the folded project sends out too.
func TestAFoldFollowsItsTargetOutOfMemory(t *testing.T) {
	cases := map[string]struct {
		setup func(t *testing.T, home string) (exclude []string)
		why   string // "": sent
	}{
		"its directory excluded": {func(t *testing.T, home string) []string {
			return []string{mkdir(t, home, "src", "vault")}
		}, "privacy.exclude_paths contains"},
		"its .backsight.toml names it, its directory excluded": {func(t *testing.T, home string) []string {
			dir := mkdir(t, home, "src", "v2")
			_ = os.WriteFile(filepath.Join(dir, ".backsight.toml"), []byte("project = \"vault\"\n"), 0o600)
			return []string{dir}
		}, "privacy.exclude_paths contains"},
		"another project excluded": {func(t *testing.T, home string) []string {
			return []string{mkdir(t, home, "src", "other")}
		}, ""},
		"never seen on this PC": {func(*testing.T, string) []string { return nil }, ""},
		"a parent of its directory excluded": {func(t *testing.T, home string) []string {
			recordWork(t, home, mkdir(t, home, "src", "private", "vault"))
			return []string{filepath.Join(home, "src", "private")}
		}, "privacy.exclude_paths contains"},
		"retain = false in its directory": {func(t *testing.T, home string) []string {
			dir := mkdir(t, home, "src", "vault")
			_ = os.WriteFile(filepath.Join(dir, ".backsight.toml"), []byte("retain = false\n"), 0o600)
			recordWork(t, home, dir)
			return nil
		}, ".backsight.toml"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			appendConfig(t, home, foldedOut(c.setup(t, home)...))
			t.Chdir(filepath.Join(home, "billing"))
			before := retained.Load()
			for _, args := range [][]string{{"Keep PostgreSQL 16 (2026-12-10)."}, {"--project", "billing", "Keep Go 1.27 (2026-12-10)."}, {"--project", "vault", "Keep Redis 8 (2026-12-10)."}} {
				code, out, errOut := run(t, append([]string{"store", "--kind", "decision"}, args...)...)
				switch {
				case c.why == "" && code != output.OK:
					t.Errorf("%v: exit %d\n%s%s", args, code, out, errOut)
				case c.why != "" && (code != output.Blocked || !strings.Contains(errOut+out, c.why) ||
					!strings.Contains(errOut+out, "kept out of memory on this PC") && !strings.Contains(errOut+out, "project vault is excluded from memory")):
					t.Errorf("%v: exit %d, want a refusal saying %q\n%s%s", args, code, c.why, out, errOut)
				}
			}
			want := map[bool]int64{true: 3, false: 0}[c.why == ""]
			if got := retained.Load() - before; got != want {
				t.Errorf("%d note(s) sent, want %d", got, want)
			}
			// a note for another project is not refused
			if code, out, errOut := run(t, "store", "--kind", "decision", "--project", "shop", "Keep Vue 3 (2026-12-10)."); code != output.OK {
				t.Errorf("another project: exit %d\n%s%s", code, out, errOut)
			}
			_, checks := doctorChecks(t)
			if got := checks["projects-foldable"]; (got.Status == doctor.Warn) != (c.why != "") || !strings.Contains(got.Detail, c.why) ||
				(c.why != "" && !strings.Contains(got.Fix, "backsight projects fold --undo billing")) {
				t.Errorf("doctor: %+v", got)
			}
		})
	}
}

// A directory that is missing (an unmounted disk, a checkout removed)
// keeps nothing out, the target's own or an excluded one no record ties to
// the target: the folded project's turns and notes go out, and the
// target's own notes and reports too.
func TestAMissingDirectoryKeepsNoFoldIn(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, home string) []string{
		"an excluded directory, the target's never recorded": func(_ *testing.T, home string) []string { return []string{filepath.Join(home, "gone", "v2")} },
		"the target's directory": func(t *testing.T, home string) []string {
			recordWork(t, home, filepath.Join(home, "gone", "vault"))
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := importHome(t)
			appendConfig(t, home, foldedOut(setup(t, home)...))
			t.Chdir(mkdir(t, home, "billing"))
			for _, p := range []string{"billing", "vault"} {
				if code, out, errOut := run(t, "store", "--kind", "decision", "--project", p, "Keep "+p+" on PostgreSQL 16 (2026-12-10)."); code != output.OK {
					t.Errorf("a note for %s: exit %d\n%s%s", p, code, out, errOut)
				}
			}
			withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
			tick(t) // sessions are sent from now on
			writeTranscript(t, home, "s1", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
			withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
			report := retain.NewSubagentNote("claude-memory", "s1", "ag1", "general-purpose", "vault", padTo("Fixed the cart.", 450), now())
			if _, err := retain.NotesOutbox(pathsOf(home)).Append(report); err != nil {
				t.Fatal(err)
			}
			from := len(retainedDocIDs)
			tick(t)
			got := retainedDocIDs[from:]
			if !slices.Contains(got, report.DocumentID) || !slices.Contains(got, "conversation:s1") {
				t.Errorf("sent %v, want the target's report and the folded project's session", got)
			}
			for i, tags := range retainedTags[from:] {
				if !strings.HasPrefix(tags, "project:vault,") {
					t.Errorf("%s sent under %q", got[i], tags)
				}
			}
		})
	}
}

// The target has two checkouts, one excluded. What a session in the other
// one sends is judged by that directory alone, as without a fold: its
// turns, its notes and the reports it queued go out. What reaches the
// target through the alias does not.
func TestAFoldLeavesItsTargetsOwnWorkAlone(t *testing.T) {
	home := importHome(t)
	open, shut, billing := mkdir(t, home, "src", "vault"), mkdir(t, home, "clients", "vault"), mkdir(t, home, "billing")
	recordWork(t, home, open)
	appendConfig(t, home, foldedOut(shut))
	d := pathsOf(home)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	tick(t) // sessions are sent from now on
	withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
	from := len(retainedDocIDs)
	for _, c := range []struct{ sid, dir, named string }{{"own", open, "vault"}, {"folded", billing, "billing"}} {
		t.Chdir(c.dir)
		for _, args := range [][]string{nil, {"--project", c.named}} {
			code, out, errOut := run(t, append(append([]string{"store", "--kind", "decision"}, args...), "Keep PostgreSQL 16 for "+c.named+strconv.Itoa(len(args))+" (2026-12-10).")...)
			if want := map[string]int{"own": output.OK, "folded": output.Blocked}[c.sid]; code != want {
				t.Errorf("a note of %s, %v: exit %d, want %d\n%s%s", c.named, args, code, want, out, errOut)
			}
		}
		writeTranscript(t, home, c.sid, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
		path := filepath.Join(home, ".claude", "projects", "-home-u-billing", c.sid+".jsonl")
		raw, _ := os.ReadFile(path)
		_ = os.WriteFile(path, []byte(strings.Replace(string(raw), testtool.JSONPath(billing), testtool.JSONPath(c.dir), 1)), 0o600)
		fire(t, "subagent-stop", map[string]any{"session_id": c.sid, "agent_id": "ag1", "agent_type": "general-purpose", "cwd": c.dir,
			"transcript_path": subagentTranscript(t, c.sid, "ag1"), "last_assistant_message": padTo("Fixed the cart.", 450)})
	}
	if n, _ := retain.NotesOutbox(d).Pending(); n != 2 {
		t.Fatalf("%d report(s) queued, want 2", n)
	}
	tick(t)
	var notes, rest []string
	for i, id := range retainedDocIDs[from:] {
		if strings.HasPrefix(id, "note:") {
			notes = append(notes, id)
		} else {
			rest = append(rest, id)
		}
		if tags := retainedTags[from+i]; !strings.HasPrefix(tags, "project:vault,") {
			t.Errorf("%s sent under %q", id, tags)
		}
	}
	slices.Sort(rest)
	if want := []string{"conversation:own", "subagent:own:ag1"}; len(notes) != 2 || !slices.Equal(rest, want) {
		t.Errorf("sent %d note(s) and %v, want 2 and %v", len(notes), rest, want)
	}
}

// Doctor still speaks of a retired project whose checkout is gone, the
// usual case: a fold made on another PC, and one to make.
func TestDoctorNamesAFoldOfARemovedCheckout(t *testing.T) {
	home := devInstall(t, true)
	newFoldBank(t, home)
	recordWork(t, home, filepath.Join(home, "gone", "vault"))
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 4, 0, 0, 0, time.UTC)
	withClock(t, at)
	names := map[string][]recall.ProjectCount{}
	for i := range 12 {
		names["name"+strconv.Itoa(i)] = []recall.ProjectCount{{Project: "vault", Count: 3}, {Project: "shop", Count: 3}}
	}
	idx := recall.Index{BuiltAt: at, Names: names, Known: []recall.ProjectInfo{
		{Name: "vault", Memories: 80, Last: at.AddDate(0, -3, 0)}, {Name: "shop", Memories: 90, Last: at}}}
	if err := idx.Save(d.EntitiesFile()); err != nil {
		t.Fatal(err)
	}
	if _, checks := doctorChecks(t); checks["projects-foldable"].Status != doctor.Info || !strings.Contains(checks["projects-foldable"].Fix, "backsight projects fold vault --into shop --plan") {
		t.Errorf("a fold to make: %+v", checks["projects-foldable"])
	}
	if _, err := retain.RecordFold(t.Context(), clientOf(t, cfg), cfg.Server.Bank, "vault", "shop", at, nil); err != nil {
		t.Fatal(err)
	}
	if _, checks := doctorChecks(t); checks["projects-foldable"].Status != doctor.Warn || !strings.Contains(checks["projects-foldable"].Fix, "backsight projects fold vault --into shop") {
		t.Errorf("a fold made on another PC: %+v", checks["projects-foldable"])
	}
}

// After old is folded into new, then new kept out of memory, both stop,
// at every place something is sent: a session's turns, a queued note, a
// queued subagent report, a memory server's note, an import. Let back in,
// what waited goes out.
func TestBothStopOnceTheFoldsTargetIsPaused(t *testing.T) {
	home, _ := queuedImport(t, map[string]string{"a.md": "alpha"}, "--project", "billing")
	d := pathsOf(home)
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	vault := mkdir(t, home, "src", "vault")
	mkdir(t, home, "billing")
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
	t.Chdir(vault)
	code, out, errOut := run(t, "pause", "--project")
	if code != output.OK || !strings.Contains(out, "the projects folded into it (projects.aliases) follow it: billing") {
		t.Fatalf("pause: exit %d\n%s%s", code, out, errOut)
	}
	tick(t) // sessions are sent from now on
	writeTranscript(t, home, "s1", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
	note := retain.NewNote("claude-memory", "decision", "billing", "Keep PostgreSQL 16.", now())
	report := retain.NewSubagentNote("claude-memory", "s1", "ag1", "general-purpose", "billing", padTo("Fixed the cart.", 450), now())
	for _, n := range []retain.Note{note, report} {
		if _, err := retain.NotesOutbox(d).Append(n); err != nil {
			t.Fatal(err)
		}
	}
	from := len(retainedDocIDs)
	// the note held is no failure of the tick
	if r := tick(t); r.Status != "done" || r.Notes.Kept != 1 || r.Notes.Held != 1 {
		t.Errorf("tick %s, notes %+v", r.Status, r.Notes)
	}
	if got := retainedDocIDs[from:]; len(got) != 0 {
		t.Errorf("sent while the target is kept out: %v", got)
	}
	if code, _, _ := run(t, "import", t.TempDir(), "--plan", "--project", "billing"); code != output.Blocked {
		t.Errorf("import for the folded project: exit %d", code)
	}
	if code, out, errOut := run(t, "resume", "--project"); code != output.OK {
		t.Fatalf("resume: exit %d\n%s%s", code, out, errOut)
	}
	tick(t)
	got := retainedDocIDs[from:]
	if !slices.Contains(got, note.DocumentID) || slices.Contains(got, report.DocumentID) || !slices.ContainsFunc(got, func(id string) bool { return strings.HasPrefix(id, "import:") }) {
		t.Errorf("sent once let back in: %v", got)
	}
	for i, tags := range retainedTags[from:] {
		if !strings.HasPrefix(tags, "project:vault,") {
			t.Errorf("%s sent under %q", got[i], tags)
		}
	}
}

// A memory server's session follows what changes while it is open: a fold
// made since, then its target excluded, then the fold undone.
func TestAnOpenMemoryServerFollowsAFold(t *testing.T) {
	home := hookHome(t)
	billing := filepath.Join(home, "billing")
	t.Chdir(billing)
	cs := mcpConnect(t, home) // its session's project: billing
	cfg := pathsOf(home).ConfigFile()
	base, _ := os.ReadFile(cfg)
	recallAnswer = "[]"
	store := func(extra, text, want string) {
		t.Helper()
		if err := os.WriteFile(cfg, append(slices.Clone(base), []byte("\n"+extra+"\n")...), 0o600); err != nil {
			t.Fatal(err)
		}
		n := len(retainedTags)
		out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "decision", "text": text})
		switch {
		case want == "" && (!isErr || len(retainedTags) != n || !strings.Contains(out, "kept out of memory on this PC")):
			t.Errorf("%s: %v %s, sent %q", extra, isErr, out, retainedTags[n:])
		case want != "" && (isErr || len(retainedTags) != n+1 || !strings.HasPrefix(retainedTags[n], want)):
			t.Errorf("%s: %v %s, sent %q, want %s", extra, isErr, out, retainedTags[n:], want)
		}
	}
	store("", "Keep PostgreSQL 16 (2026-12-10).", "project:billing,")
	store("[projects]\naliases = { \"billing\" = \"vault\" }", "Keep Go 1.27 (2026-12-10).", "project:vault,")
	store(foldedOut(mkdir(t, home, "src", "vault")), "Keep Redis 8 (2026-12-10).", "")
	store("", "Keep Vue 3 (2026-12-10).", "project:billing,")
}

// Notes and reports wait under the name they were given, so that one of
// the target's checkouts excluded meanwhile holds back what the alias
// brings, a note named for the folded project from anywhere included, and
// not what was named for the target itself.
func TestQueuedWorkKeepsTheNameItWasGiven(t *testing.T) {
	home := hookHome(t)
	billing, shop := filepath.Join(home, "billing"), mkdir(t, home, "shop")
	mkdir(t, home, "src", "vault")
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
	t.Chdir(shop)
	cs := mcpConnect(t, home)
	recallAnswer = "[]"
	retainStatus.Store(http.StatusServiceUnavailable) // the notes wait here
	for i, p := range []string{"billing", "vault"} {
		if out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "decision", "project": p, "text": "Keep PostgreSQL 1" + strconv.Itoa(i) + " (2026-12-10)."}); isErr || !strings.Contains(out, "vault") {
			t.Errorf("memory_store for %s: %v %s", p, isErr, out)
		}
		if code, out, errOut := run(t, "store", "--kind", "decision", "--project", p, "Keep Redis "+strconv.Itoa(i)+" (2026-12-10)."); code != output.OK || !strings.Contains(out, "project vault") {
			t.Errorf("store for %s: exit %d %s%s", p, code, out, errOut)
		}
	}
	var named []string
	for _, n := range queuedNotes(t, home) {
		named = append(named, n.Project)
	}
	if want := []string{"billing", "billing", "vault", "vault"}; !slices.Equal(named, want) {
		t.Errorf("queued for %v, want %v", named, want)
	}
	// In the folded project's directory, a note that names no project is
	// that project's; one that names the target is the target's.
	t.Chdir(billing)
	for i, args := range [][]string{nil, {"--project", "vault"}} {
		if code, out, errOut := run(t, append([]string{"store", "--kind", "decision", "Keep Go 1." + strconv.Itoa(i) + " (2026-12-10)."}, args...)...); code != output.OK || !strings.Contains(out, "project vault") {
			t.Errorf("store %v: exit %d %s%s", args, code, out, errOut)
		}
	}
	cs = mcpConnect(t, home)
	for i, p := range []string{"", "vault"} {
		call(t, cs, "memory_store", map[string]any{"kind": "decision", "project": p, "text": "Keep Vue " + strconv.Itoa(i) + " (2026-12-10)."})
	}
	var here []string
	for _, n := range queuedNotes(t, home)[len(named):] {
		here = append(here, n.Project)
	}
	if want := []string{"billing", "vault", "billing", "vault"}; !slices.Equal(here, want) {
		t.Errorf("from its directory, queued for %v, want %v", here, want)
	}
	cfg, sec, _ := loadServerConfig()
	f, err := newFlusher(pathsOf(home), home, cfg, sec, sendsGeneration(pathsOf(home)), false)
	if err != nil {
		t.Fatal(err)
	}
	if p := f.ReportProject(billing); p != "billing" {
		t.Errorf("a rebuilt report is queued for %s", p)
	}
}

// A correction stored by memory_credit in a folded project whose target
// is kept out of memory is refused, and the memory is not retired.
func TestMemoryCreditRefusesAKeptOutFoldTarget(t *testing.T) {
	cs, home := creditSession(t)
	showForeign(t, home) // cccccccc is project other's
	vault := mkdir(t, home, "src", "vault")
	appendConfig(t, home, "[projects]\naliases = { \"other\" = \"vault\" }\n[privacy]\nexclude_paths = ["+testtool.TOMLStr(vault)+"]")
	before := retained.Load()
	out, isErr := call(t, cs, "memory_credit", verdict("wrong", "cccccccc"))
	if !isErr || !strings.Contains(out, "project other is folded into vault, kept out of memory on this PC") || !nothingStored(t, home, before) || len(patches()) != 0 {
		t.Errorf("%v %s, patches %q", isErr, out, patches())
	}
	raw, _ := os.ReadFile(pathsOf(home).ConfigFile())
	_ = os.WriteFile(pathsOf(home).ConfigFile(), []byte(strings.Replace(string(raw), testtool.TOMLStr(vault), "", 1)), 0o600)
	if out, isErr := call(t, cs, "memory_credit", verdict("wrong", "cccccccc")); isErr || !strings.HasPrefix(retainedTags[len(retainedTags)-1], "project:vault,") {
		t.Errorf("no longer kept out: %v %s, sent under %q", isErr, out, retainedTags[len(retainedTags)-1])
	}
}

// resend-failed --project refuses a folded project whose target is kept
// out of memory, nothing recorded; an excluded folded project's directory
// is refused as itself; else the turns go to the target.
func TestResendFailedRefusesAKeptOutFoldTarget(t *testing.T) {
	home := heldGoneSession(t)
	vault := mkdir(t, home, "src", "vault")
	cfg := pathsOf(home).ConfigFile()
	raw, _ := os.ReadFile(cfg)
	resend := func(extra string, args ...string) (int, string) {
		t.Helper()
		if err := os.WriteFile(cfg, append(slices.Clone(raw), []byte("\n[projects]\naliases = { \"ledger\" = \"vault\" }\n"+extra)...), 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, errOut := run(t, append([]string{"retain", "resend-failed", "--session", "settled", "--project", "ledger"}, args...)...)
		return code, out + errOut
	}
	out := "[privacy]\nexclude_paths = ["
	for _, args := range [][]string{{"--plan"}, {"--answer", "resend=yes"}} {
		if code, text := resend(out+testtool.TOMLStr(vault)+"]\n", args...); code != output.Blocked || !strings.Contains(text, "project ledger is folded into vault, kept out of memory") {
			t.Errorf("%v: exit %d\n%s", args, code, text)
		}
	}
	if code, text := resend(out+testtool.TOMLStr(mkdir(t, home, "src", "ledger"))+"]\n", "--plan"); code != output.Blocked || !strings.Contains(text, "project ledger is kept out of memory") {
		t.Errorf("the folded project excluded: exit %d\n%s", code, text)
	}
	if len(deletedDocs()) != 0 {
		t.Errorf("deleted %v", deletedDocs())
	}
	if code, text := resend("", "--plan"); code != output.OK || !strings.Contains(text, "1 record(s) to vault") {
		t.Errorf("nothing kept out: exit %d\n%s", code, text)
	}
}

// A session sent before its project was folded on another PC is not sent
// again from a PC without the alias: the plan holds it, with the command.
func TestResendFailedWaitsForAFoldMadeElsewhere(t *testing.T) {
	home := heldGoneSession(t)
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retain.RecordFold(t.Context(), clientOf(t, cfg), cfg.Server.Bank, "ledger", "vault", now(), nil); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, "retain", "resend-failed", "--session", "settled", "--project", "ledger", "--answer", "resend=yes")
	if code != output.OK || !strings.Contains(out, "backsight projects fold ledger --into vault") || len(deletedDocs()) != 0 {
		t.Errorf("exit %d, deleted %v\n%s%s", code, deletedDocs(), out, errOut)
	}
	if code, out, errOut := run(t, "retain", "resend-failed", "--session", "settled", "--project", "shop", "--plan"); code != output.OK || !strings.Contains(out, "record(s) to shop") {
		t.Errorf("a project not folded: exit %d\n%s%s", code, out, errOut)
	}
}

// A correction is queued under the name it goes by: the memories' project
// when they share one, as if asked for; else the session's, as the session's
// directory names it, so that a fold's target kept out holds it.
func TestACorrectionIsQueuedUnderTheNameItGoesBy(t *testing.T) {
	const pool = "eeeeeeee-0000-4000-8000-000000000005"
	for name, c := range map[string]struct {
		ids  []string
		want string
	}{
		"the target's memory":                    {[]string{creditA}, "vault"},
		"memories of two projects, the pool one": {[]string{creditA, pool}, "proj"},
	} {
		t.Run(name, func(t *testing.T) {
			cs, home := creditSessionWith(t, "\n[projects]\naliases = { \"proj\" = \"vault\" }\n")
			_ = session.WriteLive(pathsOf(home).SessionsDir(), 4848, session.Live{SessionID: "S", Cwd: mkdir(t, home, "proj"), Project: "vault", At: time.Now()})
			showItems(t, home, "S", "search", "vault", feedback.Item{ID: creditA, Rank: 1, Project: "vault"}, feedback.Item{ID: pool, Rank: 2, Project: ".claude"})
			rawFactIn("vault", creditA)
			rawFactIn(".claude", pool)
			retainStatus.Store(http.StatusServiceUnavailable)
			t.Cleanup(func() { retainStatus.Store(0) })
			out, _ := call(t, cs, "memory_credit", verdict("wrong", c.ids...))
			if notes := queuedNotes(t, home); len(notes) != 1 || notes[0].Project != c.want {
				t.Errorf("queued %+v, want one under %s\n%s", notes, c.want, out)
			}
		})
	}
}

// While this PC cannot tell whether the fold's target is kept out, what
// the alias brings waits: the turns, which nothing handles for good, the
// reports and the notes. The other sessions go on, and everything goes
// once it can tell. Only an exclusion of the target's own directory keeps
// the turns and the reports out for good.
func TestWhatAFoldBringsWaitsOnADoubt(t *testing.T) {
	for name, c := range map[string]struct {
		doubt, clear func(t *testing.T, home, vault string)
		forGood      bool
	}{
		"the record of the projects unreadable": {
			doubt: func(t *testing.T, home, _ string) {
				dir := pathsOf(home).AttributionDir()
				_ = os.MkdirAll(dir, 0o700)
				if err := errors.Join(os.Rename(dir, dir+".away"), os.WriteFile(dir, nil, 0o600)); err != nil {
					t.Fatal(err)
				}
			},
			clear: func(t *testing.T, home, _ string) {
				dir := pathsOf(home).AttributionDir()
				if err := errors.Join(os.Remove(dir), os.Rename(dir+".away", dir)); err != nil {
					t.Fatal(err)
				}
			}},
		"a namesake's checkout kept out": {
			doubt: func(t *testing.T, home, _ string) {
				recordRoot(t, home, "n1", "vault", putDir(t, filepath.Join(home, "clients", "vault"), "retain = false\n"))
			},
			clear: func(t *testing.T, home, _ string) {
				_ = os.Remove(filepath.Join(home, "clients", "vault", ".backsight.toml"))
			}},
		"a broken .backsight.toml": {
			doubt: func(t *testing.T, _, vault string) { putDir(t, vault, "retain = [\n") },
			clear: func(t *testing.T, _, vault string) { _ = os.Remove(filepath.Join(vault, ".backsight.toml")) }},
		"its own directory excluded": {forGood: true,
			doubt: func(t *testing.T, home, vault string) {
				raw, _ := os.ReadFile(pathsOf(home).ConfigFile())
				_ = os.WriteFile(pathsOf(home).ConfigFile()+".was", raw, 0o600)
				appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(vault)+"]")
			},
			clear: func(t *testing.T, home, _ string) {
				_ = os.Rename(pathsOf(home).ConfigFile()+".was", pathsOf(home).ConfigFile())
			}},
	} {
		t.Run(name, func(t *testing.T) {
			home := importHome(t)
			d := pathsOf(home)
			vault, billing, shop := mkdir(t, home, "src", "vault"), mkdir(t, home, "billing"), mkdir(t, home, "shop")
			recordRoot(t, home, "v1", "vault", vault)
			appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
			withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
			tick(t) // sessions are sent from now on
			for sid, dir := range map[string]string{"a-folded": billing, "b-other": shop} {
				writeTranscript(t, home, sid, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
				path := filepath.Join(home, ".claude", "projects", "-home-u-billing", sid+".jsonl")
				raw, _ := os.ReadFile(path)
				_ = os.WriteFile(path, []byte(strings.Replace(string(raw), testtool.JSONPath(billing), testtool.JSONPath(dir), 1)), 0o600)
			}
			withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
			for _, n := range []retain.Note{retain.NewNote("claude-memory", "decision", "billing", "Keep PostgreSQL 16.", now()),
				retain.NewSubagentNote("claude-memory", "a-folded", "ag1", "general-purpose", "billing", padTo("Fixed the cart.", 450), now())} {
				if _, err := retain.NotesOutbox(d).Append(n); err != nil {
					t.Fatal(err)
				}
			}
			sent := func(from int) []string {
				var out []string
				for _, id := range retainedDocIDs[from:] {
					out = append(out, regexp.MustCompile(`^note:.*`).ReplaceAllString(id, "note"))
				}
				slices.Sort(out)
				return out
			}
			c.doubt(t, home, vault)
			from := len(retainedDocIDs)
			for range 2 { // a later tick handles nothing either
				if r := tick(t); r.Status != "done" {
					t.Errorf("tick %s", r.Status)
				}
			}
			if got := sent(from); !slices.Equal(got, []string{"conversation:b-other"}) {
				t.Errorf("in doubt, sent %v, want the other session only", got)
			}
			_, text, _ := run(t, "doctor")
			if says := strings.Contains(text, "what billing sends waits on this PC"); says == c.forGood || !strings.Contains(text, "billing is folded into vault, kept out of memory on this PC") {
				t.Errorf("doctor, waiting %v:\n%s", says, text)
			}
			c.clear(t, home, vault)
			from = len(retainedDocIDs)
			tick(t)
			want := []string{"conversation:a-folded", "note", "subagent:a-folded:ag1"}
			if c.forGood {
				want = []string{"note"}
			}
			if got := sent(from); !slices.Equal(got, want) {
				t.Errorf("once it can tell, sent %v, want %v", got, want)
			}
			for i, tags := range retainedTags[from:] {
				if !strings.HasPrefix(tags, "project:vault,") {
					t.Errorf("%s sent under %q", retainedDocIDs[from+i], tags)
				}
			}
		})
	}
}

// foldKeptOut is asked once per project folded into, whatever the number
// of sessions.
func TestFoldKeptOutJudgesATargetOnce(t *testing.T) {
	home := hookHome(t)
	vault := mkdir(t, home, "src", "vault")
	d := pathsOf(home)
	cfg := config.Default(d, home)
	cfg.Projects.Aliases = map[string]string{"billing": "vault", "shop": "vault"}
	cfg.Privacy.ExcludePaths = []string{vault}
	out := foldKeptOut(d, home, cfg)
	for i, p := range []string{"billing", "shop", "billing"} {
		if why, doubt := out(p); doubt || !strings.Contains(why, "vault") {
			t.Errorf("call %d, %s: %q, in doubt %v", i, p, why, doubt)
		}
		cfg.Privacy.ExcludePaths[0] = filepath.Join(home, "nothing"+strconv.Itoa(i)) // judged again, it would not name vault
	}
	for _, p := range []string{"vault", "other"} {
		if why, _ := out(p); why != "" {
			t.Errorf("%s: no alias leads from it", p)
		}
	}
}

// Recall from a folded project's directory reads the project it was folded
// into, as the hooks do; that project is judged by its name, as one asked
// for, by `backsight recall` and the read-only server alike. Asked for by
// its old name, the scope read is the new one, and so is the name judged.
func TestRecallOfAFoldedProjectJudgesWhatItReads(t *testing.T) {
	home := hookHome(t)
	billing := filepath.Join(home, "billing")
	vault := putDir(t, filepath.Join(home, "src", "vault"), "")
	recordRoot(t, home, "v1", "vault", vault)
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
	recallAnswer = hits(0.9)
	t.Chdir(billing)
	search := func(projects ...string) map[string]any {
		return map[string]any{"queries": []string{"billing postgres"}, "projects": projects}
	}
	if code, res, out := recallJSON(t, "--cwd", billing); code != 0 || res.Project != "vault" || !searchedTag("project:vault") {
		t.Errorf("from the folded directory: exit %d, tags %v\n%s", code, recallTags, out)
	}
	cs, done := mcpCommand(t, "mcp", "--read-only")
	defer func() { _ = cs.Close(); <-done }()
	for _, args := range []map[string]any{search(), search("billing"), search("vault")} {
		if out, isErr := call(t, cs, "memory_search", args); isErr {
			t.Errorf("%v: %s", args, out)
		}
	}

	putDir(t, vault, "retain = false\n")
	for _, args := range [][]string{{"--cwd", billing}, {"--project", "billing"}, {"--project", "vault"}} {
		recallQueries = nil
		if code, _, out := recallJSON(t, args...); code != output.Blocked || !strings.Contains(out, "project vault is excluded from memory") || len(recallQueries) != 0 {
			t.Errorf("recall %v, vault kept out: exit %d, %d searches\n%s", args, code, len(recallQueries), out)
		}
	}
	for _, args := range []map[string]any{search(), search("billing"), search("vault")} {
		recallQueries = nil
		if out, isErr := call(t, cs, "memory_search", args); !isErr || !strings.Contains(out, "project vault is excluded from memory") || len(recallQueries) != 0 {
			t.Errorf("read-only %v, vault kept out: error %v, %d searches\n%s", args, isErr, len(recallQueries), out)
		}
	}
}

// From a third directory, a folded project asked for by its old name is
// read under the new one: refused when either name is kept out, its own
// directory excluded as much as its target. Without the alias, the old
// name alone would be refused; the fold must not open it.
func TestAFoldedNameAskedForIsJudgedUnderBothNames(t *testing.T) {
	for name, keepOut := range map[string]func(t *testing.T, home, billing, vault string){
		"its own directory excluded": func(t *testing.T, home, billing, _ string) {
			appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(billing)+"]")
		},
		"its target kept out": func(t *testing.T, _, _, vault string) { putDir(t, vault, "retain = false\n") },
	} {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			billing := filepath.Join(home, "billing")
			recordRoot(t, home, "b1", "billing", billing)
			vault := putDir(t, filepath.Join(home, "src", "vault"), "")
			recordRoot(t, home, "v1", "vault", vault)
			appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"vault\" }")
			keepOut(t, home, billing, vault)
			recallAnswer = hits(0.9)
			t.Chdir(mkdir(t, home, "elsewhere"))
			recallQueries = nil
			if code, _, out := recallJSON(t, "--project", "billing"); code != output.Blocked || !strings.Contains(out, "is excluded from memory") || len(recallQueries) != 0 {
				t.Errorf("recall --project billing: exit %d, %d searches\n%s", code, len(recallQueries), out)
			}
			cs, done := mcpCommand(t, "mcp", "--read-only")
			defer func() { _ = cs.Close(); <-done }()
			recallQueries = nil
			if out, isErr := call(t, cs, "memory_search", map[string]any{"queries": []string{"billing postgres"}, "projects": []string{"billing"}}); !isErr || !strings.Contains(out, "is excluded from memory") || len(recallQueries) != 0 {
				t.Errorf("read-only, billing asked for: error %v, %d searches\n%s", isErr, len(recallQueries), out)
			}
		})
	}
}
