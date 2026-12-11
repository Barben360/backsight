package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Barben360/backsight/internal/attribution"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/testtool"
)

// recordRoot records, as a flush of session sid does, a turn whose work
// was in project's main checkout root.
func recordRoot(t *testing.T, home, sid, project, root string) {
	t.Helper()
	raw, err := json.Marshal(retain.TurnEntry{Session: sid, Turn: "u1", At: time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC), Base: "proj", Applied: "proj",
		Votes: attribution.Votes{Explicit: []attribution.Count{{Project: project, N: 3}}, Roots: map[string]string{project: root}}})
	if err != nil {
		t.Fatal(err)
	}
	putAttribution(t, home, sid, "main.jsonl", string(raw)+"\n")
}

// recordLaunch records a session launched in dir and filed under project,
// none of whose turns left evidence (what an excluded session leaves).
func recordLaunch(t *testing.T, home, sid, project, dir string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"launch": dir, "project": project})
	if err != nil {
		t.Fatal(err)
	}
	putAttribution(t, home, sid, "main.json", string(raw))
}

func putAttribution(t *testing.T, home, sid, file, text string) {
	t.Helper()
	dir := filepath.Join(pathsOf(home).AttributionDir(), sid)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// putDir makes dir, with a .backsight.toml holding toml unless empty.
func putDir(t *testing.T, dir, toml string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if toml != "" {
		if err := os.WriteFile(filepath.Join(dir, ".backsight.toml"), []byte(toml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// keptOutByName installs a machine whose record knows project "other" by
// its work and project "third" by a launch directory only, both kept out:
// by retain = false in their checkouts, or by an excluded parent.
var keptOutByName = map[string]func(t *testing.T, home string){
	"retain = false": func(t *testing.T, home string) {
		recordRoot(t, home, "s1", "other", putDir(t, filepath.Join(home, "src", "other"), "retain = false\n"))
		recordLaunch(t, home, "s2", "third", putDir(t, filepath.Join(home, "src", "third"), "retain = false\n"))
	},
	"an excluded parent": func(t *testing.T, home string) {
		clients := filepath.Join(home, "clients")
		recordRoot(t, home, "s1", "other", putDir(t, filepath.Join(clients, "a", "other"), ""))
		recordLaunch(t, home, "s2", "third", putDir(t, filepath.Join(clients, "b", "third"), ""))
		appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(clients)+"]")
	},
}

// A project kept out of memory is refused by its name from another
// directory, through memory_store, memory_credit and backsight store:
// nothing is queued, sent or retired. One that is not kept out, or that
// this PC has no record of, still goes through.
func TestAProjectKeptOutIsRefusedByName(t *testing.T) {
	for name, setUp := range keptOutByName {
		t.Run(name, func(t *testing.T) {
			cs, home := creditSessionWith(t, crossOn)
			showForeign(t, home)
			setUp(t, home)
			recordRoot(t, home, "s3", "open", putDir(t, filepath.Join(home, "src", "open"), ""))
			before := retained.Load()
			for id, project := range map[string]string{"cccccccc": "other", "dddddddd": "third"} {
				want := "project " + project + " is excluded from memory"
				if out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff.", "project": project}); !isErr || !strings.Contains(out, want) {
					t.Errorf("memory_store %s: %v %s", project, isErr, out)
				}
				if out, isErr := call(t, cs, "memory_credit", verdict("wrong", id)); !isErr || !strings.Contains(out, want) {
					t.Errorf("memory_credit %s: %v %s", project, isErr, out)
				}
				if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", project, "Retry with backoff."); code != output.Blocked || !strings.Contains(errOut, want) {
					t.Errorf("store %s: exit %d %s%s", project, code, out, errOut)
				}
			}
			if !nothingStored(t, home, before) || len(patches()) != 0 {
				t.Errorf("a refused note was stored or a memory retired: %d sent, patches %q", retained.Load()-before, patches())
			}
			for _, project := range []string{"open", "unrecorded", TransverseKeyword} {
				if out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff.", "project": project}); isErr {
					t.Errorf("memory_store %s: %s", project, out)
				}
				if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", project, "Retry with backoff."); code != output.OK {
					t.Errorf("store %s: exit %d %s%s", project, code, out, errOut)
				}
			}
			if got := retained.Load() - before; got != 6 {
				t.Errorf("%d notes sent, want 6", got)
			}
		})
	}
}

// Which of the checkouts recorded under a name decide: any that exists
// and is kept out; one removed since only when none is left, by its path.
func TestKeptOutByNameJudgesTheRecordedCheckouts(t *testing.T) {
	for name, c := range map[string]struct {
		setUp func(t *testing.T, home, excluded string)
		out   bool
	}{
		"one of two checkouts kept out": {func(t *testing.T, home, excluded string) {
			recordRoot(t, home, "s1", "tool", putDir(t, filepath.Join(home, "src", "tool"), ""))
			recordRoot(t, home, "s2", "tool", putDir(t, filepath.Join(excluded, "tool"), ""))
		}, true},
		"removed, from an excluded directory": {func(t *testing.T, home, excluded string) {
			recordRoot(t, home, "s1", "tool", filepath.Join(excluded, "tool"))
		}, true},
		"moved out of the excluded directory": {func(t *testing.T, home, excluded string) {
			recordRoot(t, home, "s1", "tool", filepath.Join(excluded, "tool"))
			recordRoot(t, home, "s2", "tool", putDir(t, filepath.Join(home, "src", "tool"), ""))
		}, false},
		"moved into the excluded directory": {func(t *testing.T, home, excluded string) {
			recordRoot(t, home, "s1", "tool", filepath.Join(home, "src", "tool"))
			recordRoot(t, home, "s2", "tool", putDir(t, filepath.Join(excluded, "tool"), ""))
		}, true},
		"removed, from elsewhere": {func(t *testing.T, home, _ string) {
			recordRoot(t, home, "s1", "tool", filepath.Join(home, "src", "tool"))
		}, false},
		"a record that cannot be read": {func(t *testing.T, home, _ string) {
			if err := os.MkdirAll(pathsOf(home).State, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pathsOf(home).AttributionDir(), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			excluded := filepath.Join(home, "clients")
			appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(excluded)+"]")
			c.setUp(t, home, excluded)
			before := retained.Load()
			code, out, errOut := run(t, "store", "--kind", "lesson", "--project", "tool", "Retry with backoff.")
			want, sent := output.OK, int64(1)
			if c.out {
				want, sent = output.Blocked, 0
			}
			if code != want || retained.Load()-before != sent {
				t.Errorf("exit %d, want %d; %d sent\n%s%s", code, want, retained.Load()-before, out, errOut)
			}
		})
	}
}

// The session's own project, named, is judged by the session's directory
// alone: another checkout of that name kept out does not silence it.
func TestTheSessionsOwnProjectNamedIsStored(t *testing.T) {
	cs, home := creditSession(t)
	putDir(t, filepath.Join(home, "proj"), "")
	recordRoot(t, home, "s1", "proj", putDir(t, filepath.Join(home, "old", "proj"), "retain = false\n"))
	before := retained.Load()
	out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff.", "project": "proj"})
	if isErr || retained.Load() != before+1 {
		t.Errorf("%v %s", isErr, out)
	}
}

// The transverse pool is no project's: excluding a directory of it (the
// sessions run in ~/.claude) does not refuse a user-wide rule stored from
// elsewhere, under any of its names.
func TestThePoolIsStoredWhenItsDirectoryIsExcluded(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[privacy]\nexclude_paths = [\"~/.claude\", \"~\"]") // the pool's own name comes from ~
	for _, pool := range []string{TransverseKeyword, ".claude"} {
		before := retained.Load()
		if code, out, errOut := run(t, "store", "--kind", "convention", "--project", pool, "Write in English."); code != output.OK || retained.Load() != before+1 {
			t.Errorf("%s: exit %d %s%s", pool, code, out, errOut)
		}
	}
}

// memory_store runs its checks once, before the server is asked anything.
func TestMemoryStoreChecksItsNoteOnce(t *testing.T) {
	cs, _ := creditSession(t)
	checks := 0
	noteChecked = func() { checks++ }
	t.Cleanup(func() { noteChecked = nil })
	if out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff.", "project": "shop"}); isErr || checks != 1 {
		t.Errorf("%d checks, error %v: %s", checks, isErr, out)
	}
}

// An exclude entry keeps a project's name out only when it covers the
// directory that names it: one on a subdirectory, on one linked worktree or
// on a temporary clone keeps out that directory's sessions alone.
func TestAnEntryOnAPartOfAProjectDoesNotKeepItsNameOut(t *testing.T) {
	for name, c := range map[string]struct {
		entry string // under the home
		out   bool
	}{
		"the main checkout":                {"src/tool", true},
		"a parent of it":                   {"src", true},
		"a subdirectory":                   {"src/tool/internal", false},
		"one linked worktree":              {"wt/fix", false},
		"the worktrees' directory":         {"wt", false},
		"a clone in the cache":             {".cache/tool", false},
		"a directory named in its file":    {"notes/plain", true},
		"a subdirectory of such a one":     {"notes/plain/sub", false},
		"a repository's own named subpart": {"mono/part", true},
	} {
		t.Run(name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			project := "tool"
			main := filepath.Join(home, "src", "tool")
			for _, dir := range []string{main, filepath.Join(home, ".cache", "tool")} {
				gitRepo(t, dir, "git@github.com:me/tool.git")
			}
			putDir(t, filepath.Join(main, "internal"), "")
			for _, args := range [][]string{{"-c", "user.name=u", "-c", "user.email=u@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
				{"worktree", "add", "-q", filepath.Join(home, "wt", "fix")}} {
				if out, err := exec.Command("git", append([]string{"-C", main}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			putDir(t, filepath.Join(home, "notes", "plain"), "project = \"journal\"\n")
			putDir(t, filepath.Join(home, "notes", "plain", "sub"), "")
			gitRepo(t, filepath.Join(home, "mono"), "git@github.com:me/mono.git")
			putDir(t, filepath.Join(home, "mono", "part"), "project = \"part-x\"\n")
			switch strings.Split(c.entry, "/")[0] {
			case "notes":
				project = "journal"
			case "mono":
				project = "part-x"
			}
			// Sessions ran in each of them, the excluded one included.
			recordRoot(t, home, "s1", "tool", main)
			recordLaunch(t, home, "s2", "tool", filepath.Join(home, "wt", "fix"))
			recordLaunch(t, home, "s3", "tool", filepath.Join(home, ".cache", "tool"))
			recordLaunch(t, home, "s4", "tool", filepath.Join(main, "internal"))
			recordLaunch(t, home, "s5", "journal", filepath.Join(home, "notes", "plain", "sub"))
			recordLaunch(t, home, "s6", "part-x", filepath.Join(home, "mono", "part"))
			appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(filepath.Join(home, filepath.FromSlash(c.entry)))+"]")
			want := output.OK
			if c.out {
				want = output.Blocked
			}
			if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", project, "Retry with backoff."); code != want {
				t.Errorf("exit %d, want %d\n%s%s", code, want, out, errOut)
			}
		})
	}
}

// One session's damaged record refuses nothing, and hides nothing of the
// others'.
func TestADamagedSessionRecordIsPassedOver(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	putAttribution(t, home, "s1", "main.json", "{not json")
	putAttribution(t, home, "s1", "main.jsonl", "{not json\n")
	recordLaunch(t, home, "s2", "secret", putDir(t, filepath.Join(home, "src", "secret"), "retain = false\n"))
	for project, want := range map[string]int{"shop": output.OK, "secret": output.Blocked} {
		if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", project, "Retry with backoff."); code != want {
			t.Errorf("%s: exit %d, want %d\n%s%s", project, code, want, out, errOut)
		}
	}
}

// Sessions that ran only in a worktree outside the excluded directory still
// name the project by its main checkout, which is inside.
func TestAWorktreeOutsideDoesNotFreeAnExcludedProject(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	main, wt := filepath.Join(home, "src", "tool"), filepath.Join(home, "wt", "fix")
	gitRepo(t, main, "git@github.com:me/tool.git")
	for _, args := range [][]string{{"-c", "user.name=u", "-c", "user.email=u@example.com", "commit", "-q", "--allow-empty", "-m", "first"}, {"worktree", "add", "-q", wt}} {
		if out, err := exec.Command("git", append([]string{"-C", main}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	recordLaunch(t, home, "s1", "tool", wt)
	appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(filepath.Join(home, "src"))+"]")
	if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", "tool", "Retry with backoff."); code != output.Blocked {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// A worktree removed from an excluded directory says nothing of the project
// it was of, even when the folder that held it, named like the project, is
// still there.
func TestARemovedWorktreeInAnExcludedDirectoryKeepsNothingOut(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	main, held := filepath.Join(home, "src", "tool"), putDir(t, filepath.Join(home, "wt", "tool"), "")
	gitRepo(t, main, "git@github.com:me/tool.git")
	recordRoot(t, home, "s1", "tool", main)
	recordLaunch(t, home, "s2", "tool", filepath.Join(held, "fix-1"))
	appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(filepath.Join(home, "wt"))+"]")
	if code, out, errOut := run(t, "store", "--kind", "lesson", "--project", "tool", "Retry with backoff."); code != output.OK {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// A note that names no project goes under the memory server's own when no
// hook record places the call: that name is judged as one asked for. A
// session with a record keeps its own project, judged by its directory.
func TestAnUnplacedNotesDefaultProjectIsJudgedByName(t *testing.T) {
	for name, c := range map[string]struct {
		record  time.Duration // the hook record's age from the server's start; 0: none
		pidless bool
		byID    bool // the record is found by the session id only
		refused bool
	}{
		"no record":                    {refused: true},
		"a previous run's record":      {record: -time.Minute, refused: true},
		"a call without a record":      {pidless: true, refused: true},
		"the session's hook record":    {record: time.Minute},
		"the record of the session id": {record: time.Minute, byID: true},
		"the record a call names":      {record: time.Minute, pidless: true},
	} {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			recallAnswer = "[]"
			shut, shop := putDir(t, filepath.Join(home, "src", "billing"), ""), putDir(t, filepath.Join(home, "shop"), "")
			appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(shut)+"]")
			t.Chdir(shop)
			t.Setenv("BACKSIGHT_PROJECT", "billing")
			cfg, sec, err := loadServerConfig()
			if err != nil {
				t.Fatal(err)
			}
			eng, err := newEngine(cfg, sec)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
			tool := harness.Default()
			if c.pidless {
				tool = pidlessTool{}
			}
			deps := newMCPDeps(tool, func(string) string { return "" }, pathsOf(home), home, cfg, sec, eng, sendsGeneration(pathsOf(home)))
			deps.parentPID, deps.parentStart = 4242, start
			if c.record != 0 {
				live := session.Live{SessionID: "fk1", Cwd: shop, Project: "billing", At: start.Add(c.record)}
				if c.byID {
					deps.sessionID = "fk1"
				} else {
					_ = session.WriteLive(pathsOf(home).SessionsDir(), 4242, live)
				}
				_ = session.WriteLiveSession(pathsOf(home).SessionsDir(), live)
			}
			ct, st := mcp.NewInMemoryTransports()
			if _, err := newMCPServer(deps).Connect(t.Context(), st, nil); err != nil {
				t.Fatal(err)
			}
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cs.Close() })
			before := retained.Load()
			out, isErr := callAs(t, cs, "fk1", "memory_store", map[string]any{"kind": "lesson", "text": "Retry with backoff."})
			if isErr != c.refused || c.refused && (retained.Load() != before || len(queuedNotes(t, home)) != 0 || !strings.Contains(out, "project billing is excluded from memory")) ||
				!c.refused && retained.Load() != before+1 {
				t.Errorf("refused %v, %d sent: %s", isErr, retained.Load()-before, out)
			}
		})
	}
}
