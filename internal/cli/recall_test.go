package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/feedback/ledgerdb"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/testtool"
)

// recallJSON runs backsight recall with args and --json, longPrompt on
// stdin, and decodes its envelope.
func recallJSON(t *testing.T, args ...string) (int, recallResult, string) {
	t.Helper()
	withStdin(t, longPrompt)
	code, out, _ := run(t, append([]string{"recall", "--stdin", "--json"}, args...)...)
	var env struct {
		Data recallResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	return code, env.Data, out
}

// The block recall returns is the one the prompt hook injects for the same
// prompt in the same project, with the same memories.
func TestRecallReturnsTheHookBlock(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9, 0.85, 0.8, 0.75)
	code, res, out := recallJSON(t, "--cwd", filepath.Join(home, "billing"))
	if code != 0 || res.Project != "billing" || strings.Join(res.IDs, ",") != "m1,m2,m3" || res.Block == "" || res.Partial || strings.Contains(res.Block, instructions.CreditAsk) {
		t.Fatalf("exit %d\n%s", code, out)
	}
	h := prompt(t, home, "s1", longPrompt)
	if !strings.Contains(h.Specific.Context, res.Block+"\n") {
		t.Errorf("the hook injected another block:\nhook:\n%s\nrecall:\n%s", h.Specific.Context, res.Block)
	}
	st, _ := sessions(home).Load("s1")
	var injected []string
	for _, in := range st.Injected {
		injected = append(injected, in.ID)
	}
	if !slices.Equal(injected, res.IDs) {
		t.Errorf("hook injected %v, recall answered %v", injected, res.IDs)
	}
	// Text: the block alone, the same bytes.
	withStdin(t, longPrompt)
	if code, text, _ := run(t, "recall", "--stdin", "--cwd", filepath.Join(home, "billing")); code != 0 || text != res.Block+"\n" {
		t.Errorf("text exit %d:\n%q\nwant\n%q", code, text, res.Block+"\n")
	}
	// The prompt as arguments: the same answer.
	code, out, _ = run(t, "recall", "--json", "--cwd", filepath.Join(home, "billing"), longPrompt)
	var args struct {
		Data recallResult `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &args); code != 0 || err != nil || args.Data.Block != res.Block || !slices.Equal(args.Data.IDs, res.IDs) {
		t.Errorf("arguments: exit %d\n%s", code, out)
	}
	// Nothing above the floors: an empty block, ids [], exit 0, no text.
	recallAnswer = hits(0.1)
	if code, res, out := recallJSON(t, "--cwd", filepath.Join(home, "billing")); code != 0 || res.Block != "" || res.IDs == nil || len(res.IDs) != 0 {
		t.Errorf("below the floor: exit %d\n%s", code, out)
	}
	withStdin(t, longPrompt)
	if code, text, _ := run(t, "recall", "--stdin", "--cwd", filepath.Join(home, "billing")); code != 0 || text != "" {
		t.Errorf("below the floor, text: exit %d %q", code, text)
	}
}

// treeState is every file and directory under root with its mode, size,
// time and content hash.
func treeState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Lstat(p) // not d.Info: Windows gives the parent's listing, whose times lag
		if err != nil {
			return err
		}
		v := fi.Mode().String() + " " + strconv.FormatInt(fi.Size(), 10)
		if !fi.IsDir() || runtime.GOOS != "windows" {
			// Windows moves a directory's time on its own: its entries,
			// walked too, say what changed in it.
			v += " " + fi.ModTime().String()
		}
		if fi.Mode().IsRegular() {
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			v += " " + hex.EncodeToString(sum[:])
		}
		out[p] = v
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diffTrees(before, after map[string]string) []string {
	var diff []string
	for p, v := range after {
		if before[p] != v {
			diff = append(diff, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			diff = append(diff, p+" (removed)")
		}
	}
	slices.Sort(diff)
	return diff
}

// recall writes nothing: no live-session record (a Claude Code pid is
// inherited), no session state, no telemetry (the ledger it reads is
// missing, which the hooks log), no journal, nothing anywhere under the
// home, whether it finds memories, nothing, or no server.
func TestRecallWritesNothing(t *testing.T) {
	home := hookHome(t)
	t.Setenv(claudePIDEnv, strconv.Itoa(os.Getpid()))
	t.Setenv("CLAUDE_CODE_SESSION_ID", "11111111-2222-4333-8444-555555555555")
	// The directories every run of backsight makes exist already, as on
	// an installed machine.
	if _, _, err := machine(); err != nil {
		t.Fatal(err)
	}
	recallWritesNothing(t, home)
	buildLedgerDB(t, home) // an idle ledger.db: a plain read-only open leaves -wal and -shm beside it
	recallWritesNothing(t, home)
	killedLedgerWriter(t, home) // a -wal with no -shm: a plain one creates the -shm
	recallWritesNothing(t, home)
}

// killedLedgerWriter leaves home's ledger as a process killed after a fold
// does: the fold's commits in ledger.db-wal, not yet in ledger.db, and
// ledger.json exported.
func killedLedgerWriter(t *testing.T, home string) {
	t.Helper()
	w, err := ledgerdb.OpenWriter(context.Background(), ledgerOptions(pathsOf(home), home))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Fold(context.Background(), feedbackParams(config.Config{})); err != nil {
		t.Fatal(err)
	}
	if err := w.Export(); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, sfx := range []string{"", "-wal"} {
		if files[sfx], err = os.ReadFile(ledgerDBPath(home) + sfx); err != nil {
			t.Fatal(err)
		}
	}
	if len(files["-wal"]) == 0 {
		t.Fatal("no commit left in the -wal: the fixture is no crash")
	}
	_ = w.Close()
	removeLedgerDB(t, home)
	for sfx, raw := range files {
		if err := os.WriteFile(ledgerDBPath(home)+sfx, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// With a killed writer's -wal left, recall still leaves out what the
// ledger hides: it reads ledger.json, then what was journaled since.
func TestRecallHonoursHidingsWithAKilledWritersLedger(t *testing.T) {
	home := hookHome(t)
	retireIn(t, home, "S", feedback.KindHide, "m1")
	killedLedgerWriter(t, home)
	retireIn(t, home, "S", feedback.KindHide, "m2") // journaled since the fold
	recallAnswer = hits(0.9, 0.85, 0.8)
	if code, res, out := recallJSON(t, "--project", "billing"); code != 0 || !slices.Equal(res.IDs, []string{"m3"}) {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func recallWritesNothing(t *testing.T, home string) {
	t.Helper()
	recallStatus.Store(0)
	before := treeState(t, home)
	recallAnswer = hits(0.9, 0.85)
	if code, res, out := recallJSON(t, "--cwd", filepath.Join(home, "billing")); code != 0 || len(res.IDs) != 2 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	recallAnswer = "[]"
	if code, _, out := recallJSON(t, "--project", "billing"); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	recallStatus.Store(500)
	if code, _, out := recallJSON(t, "--cwd", filepath.Join(home, "billing")); code != output.Blocked {
		t.Fatalf("server failing: exit %d\n%s", code, out)
	}
	if diff := diffTrees(before, treeState(t, home)); len(diff) > 0 {
		t.Errorf("recall changed files: %v", diff)
	}
	if tel := telemetryText(t, home); tel != "" {
		t.Errorf("telemetry written:\n%s", tel)
	}
}

// --project names the scope: the cwd plays no part, the transverse
// keyword is the pool's first alias, and a project kept out of memory is
// refused before anything is searched, as is a kept-out directory.
func TestRecallProjectScopeAndKeptOutRefusal(t *testing.T) {
	home := hookHome(t)
	secret := filepath.Join(home, "secret-work")
	_ = os.MkdirAll(secret, 0o700)
	appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(secret)+"]")
	recallAnswer = hits(0.9)

	recallTags = nil
	code, res, out := recallJSON(t, "--project", "billing")
	if code != 0 || res.Project != "billing" || !searchedTag("project:billing") {
		t.Fatalf("--project billing: exit %d tags %v\n%s", code, recallTags, out)
	}
	recallTags = nil
	code, res, out = recallJSON(t, "--project", "transverse")
	if code != 0 || res.Project != ".claude" || !searchedTag("project:.claude") {
		t.Fatalf("--project transverse: exit %d tags %v\n%s", code, recallTags, out)
	}

	for _, args := range [][]string{{"--project", "secret-work"}, {"--cwd", secret}, {"--cwd", filepath.Join(secret, "sub")}} {
		_ = os.MkdirAll(filepath.Join(secret, "sub"), 0o700)
		recallQueries, recallTags = nil, nil
		code, _, out := recallJSON(t, args...)
		if code != output.Blocked || !strings.Contains(out, "excluded from memory") {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
		if len(recallQueries) != 0 {
			t.Errorf("%v: searched %v", args, recallTags)
		}
	}
}

// searchedTag: a recall since recallTags was reset asked for tag (the
// scopes run in parallel, in no set order).
func searchedTag(tag string) bool {
	return slices.ContainsFunc(recallTags, func(tags string) bool { return slices.Contains(strings.Split(tags, ","), tag) })
}

// The exit codes programs rely on.
func TestRecallExitCodes(t *testing.T) {
	home := hookHome(t)
	billing := filepath.Join(home, "billing")
	for name, args := range map[string][]string{
		"no prompt":            {"recall", "--cwd", billing},
		"blank stdin":          {"recall", "--stdin", "--cwd", billing},
		"both ways":            {"recall", "--stdin", "--cwd", billing, "a prompt"},
		"both scopes":          {"recall", "--cwd", billing, "--project", "billing", "a prompt"},
		"empty project":        {"recall", "--project", " ", "a prompt"},
		"control in a project": {"recall", "--project", "a\x01b", "a prompt"},
		"long project":         {"recall", "--project", strings.Repeat("p", 65), "a prompt"},
		"no such directory":    {"recall", "--cwd", filepath.Join(home, "nowhere"), "a prompt"},
		"empty directory":      {"recall", "--cwd", "", "a prompt"},
	} {
		withStdin(t, "  \n")
		recallQueries = nil
		if code, _, _ := run(t, append(args, "--json")...); code != output.Usage || len(recallQueries) != 0 {
			t.Errorf("%s: exit %d, %d searches", name, code, len(recallQueries))
		}
	}

	// One scope failing: answered, partial.
	recallAnswer, recallFailTag = hits(0.9), "project:billing"
	if code, res, out := recallJSON(t, "--cwd", billing); code != 0 || !res.Partial || len(res.IDs) != 1 {
		t.Errorf("one scope down: exit %d\n%s", code, out)
	}
	// Every scope failing: blocked, the reason given.
	recallFailTag = ""
	recallStatus.Store(500)
	if code, _, out := recallJSON(t, "--cwd", billing); code != output.Blocked || !strings.Contains(out, "memory unavailable") {
		t.Errorf("server failing: exit %d\n%s", code, out)
	}
	recallStatus.Store(0)

	appendConfig(t, home, "[components]\nread = false")
	if code, _, out := recallJSON(t, "--cwd", billing); code != output.NeedsUser || !strings.Contains(out, "components.read") {
		t.Errorf("read off: exit %d\n%s", code, out)
	}

	isolate(t) // no config at all
	if code, _, out := recallJSON(t); code != output.NeedsUser {
		t.Errorf("no config: exit %d\n%s", code, out)
	}
}

// A project kept out of memory by its checkout's retain = false, or by an
// excluded parent directory, is refused by its name; the refusal names no
// path of the exclusions.
func TestRecallRefusesAProjectKeptOutByName(t *testing.T) {
	for name, setUp := range keptOutByName {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			setUp(t, home)
			recallAnswer = hits(0.9)
			for _, project := range []string{"other", "third"} {
				recallQueries = nil
				code, _, out := recallJSON(t, "--project", project)
				if code != output.Blocked || !strings.Contains(out, "project "+project+" is excluded from memory") || len(recallQueries) != 0 {
					t.Errorf("%s: exit %d, %d searches\n%s", project, code, len(recallQueries), out)
				}
				if strings.Contains(out, "clients") || strings.Contains(out, ".backsight.toml") || strings.Contains(out, "exclude_paths") {
					t.Errorf("%s: the refusal names the exclusion:\n%s", project, out)
				}
			}
		})
	}
}

// The pool is no project's: excluding ~/.claude does not close it.
func TestRecallReadsThePoolWhenItsDirectoryIsExcluded(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, "[privacy]\nexclude_paths = [\"~/.claude\", \"~\"]") // the pool's own name comes from ~
	recallAnswer = hits(0.9)
	for _, pool := range []string{TransverseKeyword, ".claude"} {
		if code, res, out := recallJSON(t, "--project", pool); code != 0 || res.Project != ".claude" || len(res.IDs) != 1 {
			t.Errorf("%s: exit %d\n%s", pool, code, out)
		}
	}
}

// --project takes nothing from the directory recall runs in: neither its
// project nor the projects its .backsight.toml relates; --cwd does.
func TestRecallProjectIgnoresTheCurrentDirectorysRelated(t *testing.T) {
	home := hookHome(t)
	billing := putDir(t, filepath.Join(home, "billing"), "related = [\"ledger\"]\n")
	t.Chdir(billing)
	recallAnswer = hits(0.9)
	if code, res, out := recallJSON(t, "--project", "shop"); code != 0 || res.Project != "shop" || len(res.Linked) != 0 || searchedTag("project:ledger") {
		t.Errorf("--project: exit %d, tags %v\n%s", code, recallTags, out)
	}
	if code, res, out := recallJSON(t); code != 0 || res.Project != "billing" || !slices.Equal(res.Linked, []string{"ledger"}) || !searchedTag("project:ledger") {
		t.Errorf("the current directory: exit %d, tags %v\n%s", code, recallTags, out)
	}
}

// The search has the prompt hook's budget, the whole of it.
func TestRecallHasThePromptBudget(t *testing.T) {
	hookHome(t)
	shortBudgets(t, 47*time.Minute, time.Minute)
	var got []time.Duration
	searchBudget = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		got = append(got, d)
		return context.WithCancel(parent)
	}
	t.Cleanup(func() { searchBudget = nil })
	recallAnswer = hits(0.9)
	if code, _, out := recallJSON(t, "--project", "billing"); code != 0 || !slices.Equal(got, []time.Duration{47 * time.Minute}) {
		t.Errorf("exit %d, budgets %v\n%s", code, got, out)
	}
}

// stdinFrom makes in the process's stdin.
func stdinFrom(t *testing.T, in io.Reader) {
	t.Helper()
	old, oldTTY := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = in, func() bool { return false }
	t.Cleanup(func() { stdin, stdinIsTerminal = old, oldTTY })
}

// A pipe its writer never closes does not hold recall: a signal (the
// command's context ending) stops the wait, and so does its own bound.
// Nothing is searched with the part read.
func TestRecallStopsWaitingForStdin(t *testing.T) {
	hookHome(t)
	old := recallStdinWait
	t.Cleanup(func() { recallStdinWait = old })
	open := func() { // a prompt written, the pipe left open
		r, w := io.Pipe()
		t.Cleanup(func() { _ = w.Close() })
		stdinFrom(t, io.MultiReader(strings.NewReader(longPrompt), r))
	}

	recallStdinWait = time.Hour
	open()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errb bytes.Buffer
	if code := ExecuteContext(ctx, []string{"recall", "--stdin", "--project", "billing"}, &out, &errb); code != output.Blocked || !strings.Contains(errb.String(), "interrupted") {
		t.Errorf("a signal: exit %d %s%s", code, out.String(), errb.String())
	}

	recallStdinWait = time.Millisecond
	open()
	if code, out, errOut := run(t, "recall", "--stdin", "--project", "billing"); code != output.Usage || !strings.Contains(errOut, "no end of input") {
		t.Errorf("the bound: exit %d %s%s", code, out, errOut)
	}
	if len(recallQueries) != 0 {
		t.Errorf("searched %q", recallQueries)
	}
}

// 1 MiB of stdin is a prompt; one byte more is refused, never cut.
func TestRecallRefusesALongerPromptThanItReads(t *testing.T) {
	hookHome(t)
	recallAnswer = hits(0.9)
	for n, want := range map[int]int{1 << 20: output.OK, 1<<20 + 1: output.Usage} {
		recallQueries = nil
		stdinFrom(t, strings.NewReader(longPrompt+strings.Repeat(" ", n-len(longPrompt))))
		code, out, errOut := run(t, "recall", "--stdin", "--project", "billing")
		if code != want || (len(recallQueries) > 0) != (want == output.OK) || (want == output.Usage && !strings.Contains(errOut, "1 MiB")) {
			t.Errorf("%d bytes: exit %d, %d searches\n%s%s", n, code, len(recallQueries), out, errOut)
		}
	}
}

// When this PC's record of its projects cannot be read, no name can be
// checked: refused, saying so, never called excluded.
func TestRecallSaysANameCannotBeChecked(t *testing.T) {
	home := hookHome(t)
	if err := os.MkdirAll(pathsOf(home).State, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathsOf(home).AttributionDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	recallAnswer = hits(0.9)
	code, _, out := recallJSON(t, "--project", "shop")
	if code != output.Blocked || !strings.Contains(out, "project shop cannot be checked") || strings.Contains(out, "is excluded") {
		t.Errorf("exit %d\n%s", code, out)
	}
}
