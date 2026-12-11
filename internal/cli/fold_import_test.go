package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/testtool"
)

// A folder imported for a project folded since is the same import under
// either name, and its plan names the project it was folded into; another
// project is still refused.
func TestImportAfterAFoldKeepsTheFolder(t *testing.T) {
	home := importHome(t)
	root := importTree(t, map[string]string{"a.md": "alpha"})
	if code, _, errOut := importFiles(t, root, "--project", "old"); code != output.OK {
		t.Fatalf("first import: exit %d %s", code, errOut)
	}
	configure(t, home, "[projects]\naliases = { \"old\" = \"new\" }")
	for _, p := range []string{"old", "new"} {
		if code, env, errOut := importFiles(t, root, "--plan", "--project", p); code != output.OK || env.Error != nil {
			t.Errorf("--project %s after the fold: exit %d %+v %s", p, code, env.Error, errOut)
		}
	}
	if code, _, _ := importFiles(t, root, "--plan", "--project", "other"); code != output.Usage {
		t.Errorf("another project: exit %d", code)
	}
}

// backfill --project reads a folded name as the project it was folded
// into, as the sessions are attributed.
func TestBackfillProjectAfterAFold(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	fastBackfill(t)
	oldSession(t, home, "oct", time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC), false)
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"ledger\" }")
	for _, p := range []string{"billing", "ledger"} {
		if _, out, _ := run(t, "retain", "backfill", "--plan", "--project", p); !strings.Contains(out, "1 session(s) to send") {
			t.Errorf("--project %s: %s", p, out)
		}
	}
}

// A folder queued for a project folded since goes out under the project
// it was folded into.
func TestTickSendsAnImportQueuedBeforeAFoldToTheNewProject(t *testing.T) {
	home, _ := queuedImport(t, map[string]string{"a.md": "alpha"}, "--project", "old")
	appendConfig(t, home, "[projects]\naliases = { \"old\" = \"new\" }")
	tick(t)
	sent := 0
	for i, d := range retainedDocIDs {
		if strings.HasPrefix(d, "import:") {
			sent++
			if !strings.HasPrefix(retainedTags[i], "project:new,") {
				t.Errorf("%s sent under %q", d, retainedTags[i])
			}
		}
	}
	if sent != 1 {
		t.Errorf("sent %v", retainedDocIDs)
	}
}

// An import queued for a folded project waits when the project it was
// folded into is excluded since, while one queued for that project itself
// goes out: no alias brought it there.
func TestAnImportForAFoldedProjectFollowsItsTargetOnly(t *testing.T) {
	home := importHome(t)
	fastBackfill(t)
	mkdir(t, home, "src", "vault")
	configure(t, home, "[projects]\naliases = { \"old\" = \"vault\" }")
	for file, p := range map[string]string{"old.md": "old", "own.md": "vault"} {
		if code, env, errOut := importFiles(t, importTree(t, map[string]string{file: file}), "--project", p); code != output.OK || env.Data.Plan.Project != "vault" {
			t.Fatalf("queue for %s: exit %d, project %q %s", p, code, env.Data.Plan.Project, errOut)
		}
	}
	shut := mkdir(t, home, "clients", "vault") // another checkout of it
	raw, _ := os.ReadFile(pathsOf(home).ConfigFile())
	configure(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(shut)+"]")
	tick(t)
	if got := importDocs(); len(got) != 1 || !strings.HasSuffix(got[0], "own.md") {
		t.Errorf("sent %v, want own.md only", got)
	}
	_ = os.WriteFile(pathsOf(home).ConfigFile(), raw, 0o600)
	tick(t)
	if got := importDocs(); len(got) != 2 || slices.ContainsFunc(retainedTags, func(tags string) bool { return strings.HasPrefix(tags, "project:old") }) {
		t.Errorf("once let back in: %v %q", got, retainedTags)
	}
}

// Codex's summary of a folded project is planned for and sent to the
// project it was folded into, once; its manifest keeps its own project,
// so that the fold's check knows it.
func TestACodexSummaryOfAFoldedProject(t *testing.T) {
	home := importHome(t)
	fastBackfill(t)
	codex, app := t.TempDir(), filepath.Join(t.TempDir(), "src", "app")
	_ = os.MkdirAll(app, 0o755)
	writeCodexFile(t, filepath.Join(codex, "memories_v2", "rollout_summaries", "2026-11-10T21-06-21-W0BO-x.md"),
		codexSummary(app, "2026-11-10T19:06:22+00:00", "the app's tests need Docker"))
	configure(t, home, "[projects]\naliases = { \"app\" = \"shop\" }")
	_, env, errOut := importFiles(t, "--from", "codex", "--codex-home", codex)
	if sends := env.Data.Plan.Sends; len(sends) != 1 || sends[0].Project != "shop" {
		t.Fatalf("plan %+v %s", sends, errOut)
	}
	if e := manifestOf(t, home).Entries[0]; e.Project != "app" {
		t.Errorf("queued for %q, want its own project", e.Project)
	}
	tick(t)
	if got := importDocs(); len(got) != 1 || !strings.HasPrefix(retainedTags[retainedOf(got[0])], "project:shop,") {
		t.Fatalf("sent %v %q", got, retainedTags)
	}
	if _, env, _ := importFiles(t, "--from", "codex", "--codex-home", codex); env.Data.Merge.Unchanged != 1 || env.Data.Plan.Files != 0 {
		t.Errorf("imported again: %+v, %d file(s) to send", env.Data.Merge, env.Data.Plan.Files)
	}
}

// What a fold moved stays in its target once undone: an import whose
// manifest was lost finds its files there and does not send them again,
// to another project. A file changed since goes to its own.
func TestAnImportRebuiltAfterAnUndoSendsNothingAgain(t *testing.T) {
	home := importHome(t)
	fastBackfill(t)
	root := importTree(t, map[string]string{"a.md": "alpha", "b.md": "beta"})
	cfg := pathsOf(home).ConfigFile()
	raw, _ := os.ReadFile(cfg)
	configure(t, home, "[projects]\naliases = { \"old\" = \"new\" }")
	importFiles(t, root, "--project", "old")
	tick(t)
	if got := importDocs(); len(got) != 2 || !strings.HasPrefix(retainedTags[retainedOf(got[0])], "project:new,") {
		t.Fatalf("not set up: %v %q", got, retainedTags)
	}
	_ = os.WriteFile(cfg, raw, 0o600)
	_ = os.RemoveAll(pathsOf(home).ImportDir())
	if _, env, _ := importFiles(t, root, "--project", "old", "--plan"); env.Data.Plan.Files != 2 {
		t.Errorf("no fold recorded, another project's documents: %d file(s) to send, want 2", env.Data.Plan.Files)
	}
	putRecord(t, home, `[{"from":"old","into":"new","at":"2026-12-10T04:00:00Z","undone":true}]`)
	if _, env, errOut := importFiles(t, root, "--project", "old", "--plan"); env.Data.Plan.Files != 0 || env.Data.Merge.Unchanged != 2 {
		t.Errorf("%d file(s) to send again, merge %+v %s", env.Data.Plan.Files, env.Data.Merge, errOut)
	}
	// The record damaged since: this PC's copy of it says as much.
	putRecord(t, home, "not a list")
	plan := func() int {
		_, env, _ := importFiles(t, root, "--project", "old", "--plan")
		return env.Data.Plan.Files
	}
	copied := retain.FoldsFile(pathsOf(home).State)
	_ = os.Remove(copied)
	if n := plan(); n != 2 {
		t.Errorf("no record read and no copy: %d file(s) to send, want 2", n)
	}
	c, err := config.Load(cfg, pathsOf(home), home)
	if err != nil {
		t.Fatal(err)
	}
	if err := retain.SaveFolds(pathsOf(home).State, retain.SendsTarget(pathsOf(home), c), []retain.Fold{{From: "old", Into: "new", At: now(), Undone: true}}); err != nil {
		t.Fatal(err)
	}
	if n := plan(); n != 0 {
		t.Errorf("no record read, this PC's copy naming the fold: %d file(s) to send again", n)
	}
	_ = os.WriteFile(filepath.Join(root, "b.md"), []byte("beta, changed"), 0o600)
	if _, env, _ := importFiles(t, root, "--project", "old", "--plan"); env.Data.Plan.Files != 1 || env.Data.Plan.Project != "old" {
		t.Errorf("a changed file: %d to send to %s", env.Data.Plan.Files, env.Data.Plan.Project)
	}
}
