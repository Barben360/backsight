package cli

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
)

// otherPCFolds writes the record of folds as another PC sharing the server
// does; pairs are from, into.
func otherPCFolds(t *testing.T, home string, pairs ...string) {
	t.Helper()
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(pairs); i += 2 {
		if _, err := retain.RecordFold(t.Context(), clientOf(t, cfg), cfg.Server.Bank, pairs[i], pairs[i+1], now(), nil); err != nil {
			t.Fatal(err)
		}
	}
}

// putRecord writes raw as the record of folds.
func putRecord(t *testing.T, home, raw string) {
	t.Helper()
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := retain.WriteControlDocument(t.Context(), clientOf(t, cfg), cfg.Server.Bank, retain.FoldsDocument, "folds", map[string]string{"folds": raw}); err != nil {
		t.Fatal(err)
	}
}

// recordOf is the folds the server records, as ReadFolds gives them.
func recordOf(t *testing.T, home string) []retain.Fold {
	t.Helper()
	d := pathsOf(home)
	cfg, _ := config.Load(d.ConfigFile(), d, home)
	folds, err := retain.ReadFolds(t.Context(), clientOf(t, cfg), cfg.Server.Bank)
	if err != nil {
		t.Fatal(err)
	}
	return folds
}

// --undo removes that project's alias alone and takes the fold out of
// force in the record, moving nothing and taking no backup; the plan
// changes nothing. What was moved stays, a re-attribution does not move
// it back, what is stored next keeps the old name, and the fold can be
// made the other way round.
func TestProjectsFoldUndo(t *testing.T) {
	home, b, dk := foldEnv(t)
	appendConfig(t, home, "[projects]\naliases = { \"x\" = \"new\" }")
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	patches, calls := len(b.patches), len(dk.calls)
	code, env, out := fold(t, "--undo", "old", "--plan")
	if code != output.OK || env.Data.Action != "planned" || !env.Data.AliasChanged || aliasesOf(t, home)["old"] != "new" || len(retain.FoldMap(recordOf(t, home))) != 1 {
		t.Fatalf("plan: exit %d\n%s", code, out)
	}
	code, out, errOut := run(t, "projects", "fold", "--undo", "old")
	if code != output.OK || !strings.Contains(out, "what the fold moved stays in new") || !strings.Contains(out, "removed old → new from projects.aliases") {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if a := aliasesOf(t, home); !maps.Equal(a, map[string]string{"x": "new"}) {
		t.Errorf("aliases %v", a)
	}
	if f := recordOf(t, home); len(f) != 1 || !f[0].Undone || f[0].From != "old" {
		t.Errorf("record %+v", f)
	}
	if code, out, errOut := run(t, "retain", "reattribute"); code != output.OK {
		t.Errorf("reattribute: exit %d\n%s%s", code, out, errOut)
	}
	if len(b.patches) != patches || len(dk.calls) != calls || len(b.tagged("", "project:old")) != 0 {
		t.Errorf("moved %v, backup %q", b.patches[patches:], dk.calls[calls:])
	}
	if code, env, out := fold(t, "--undo", "old"); code != output.Usage || env.Error == nil || !strings.Contains(env.Error.Message, "old is not folded") {
		t.Errorf("undone twice: exit %d\n%s", code, out)
	}
	if code, out, errOut := run(t, "store", "--kind", "decision", "--project", "old", "Keep Go 1.27 (2026-12-10)."); code != output.OK || !strings.Contains(out, "project old") {
		t.Errorf("store after the undo: exit %d\n%s%s", code, out, errOut)
	}
	if code, _, out := fold(t, "new", "--into", "old"); code != output.OK {
		t.Fatalf("the other way round: exit %d\n%s", code, out)
	}
	if a, f := aliasesOf(t, home), recordOf(t, home); !maps.Equal(a, map[string]string{"x": "old", "new": "old"}) || !maps.Equal(retain.FoldMap(f), map[string]string{"new": "old"}) {
		t.Errorf("aliases %v, record %+v", a, f)
	}
}

// Nothing is undone while it is not safe: a restore not finished, another
// server answering at the joined address.
func TestProjectsFoldUndoWritesNothingWhenItIsNotSafe(t *testing.T) {
	home, _, _ := foldEnv(t)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	d := pathsOf(home)
	refused := func(name, why string) {
		t.Helper()
		if code, _, out := fold(t, "--undo", "old"); code != output.Blocked || !strings.Contains(out, why) || aliasesOf(t, home)["old"] != "new" || len(retain.FoldMap(recordOf(t, home))) != 1 {
			t.Errorf("%s: exit %d, aliases %v, record %+v\n%s", name, code, aliasesOf(t, home), recordOf(t, home), out)
		}
	}
	if err := os.WriteFile(mkdir(t, filepath.Dir(d.RestoreMarker()))+"/"+filepath.Base(d.RestoreMarker()), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("a restore not finished", "restore")
	_ = os.Remove(d.RestoreMarker())
	raw, _ := os.ReadFile(d.ConfigFile())
	_ = os.WriteFile(d.ConfigFile(), []byte(strings.Replace(string(raw), "[server]", "[server]\nmode = \"remote\"", 1)), 0o600)
	if err := state.Update(d, "connect", func(s *state.State) error {
		s.RemoteServer = &state.RemoteServer{ID: "joined", Mismatch: "another"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	refused("another server", "another")
}

// An alias another edit wrote after --undo first read config.toml is
// kept: the file is read again under the lock.
func TestProjectsFoldUndoKeepsAnAliasWrittenMeanwhile(t *testing.T) {
	home, b, _ := foldEnv(t)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	path := pathsOf(home).ConfigFile()
	var once sync.Once
	b.control = func(http.ResponseWriter, *http.Request) bool { // the first read of the record: not locked yet
		once.Do(func() {
			raw, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(strings.Replace(string(raw), "aliases = {", `aliases = { "x" = "y",`, 1)), 0o600)
		})
		return false
	}
	code, _, out := fold(t, "--undo", "old")
	if a := aliasesOf(t, home); code != output.OK || !maps.Equal(a, map[string]string{"x": "y"}) {
		t.Errorf("exit %d, aliases %v\n%s", code, a, out)
	}
}

// Undoing an alias written by hand records it as undone: what it sent
// stays where it is, as for a fold.
func TestProjectsFoldUndoRecordsAnAliasWrittenByHand(t *testing.T) {
	home, _, _ := foldEnv(t)
	appendConfig(t, home, "[projects]\naliases = { \"old\" = \"new\" }")
	if code, _, out := fold(t, "--undo", "old"); code != output.OK || len(aliasesOf(t, home)) != 0 {
		t.Fatalf("exit %d, aliases %v\n%s", code, aliasesOf(t, home), out)
	}
	if f := recordOf(t, home); len(f) != 1 || f[0].From != "old" || f[0].Into != "new" || !f[0].Undone {
		t.Errorf("record %+v", f)
	}
}

// Bad uses of --undo are refused, and one the server cannot record
// changes nothing.
func TestProjectsFoldUndoRefusals(t *testing.T) {
	home, b, _ := foldEnv(t)
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	for _, args := range [][]string{{"--undo", "old", "--into", "new"}, {"old", "--undo", "old"}, {"--undo", ""}, {"--undo", "third"}, {"--undo", "old", "--answer", "backup=done"}, {}} {
		if code, out, _ := run(t, append([]string{"projects", "fold"}, args...)...); code != output.Usage {
			t.Errorf("%q: exit %d\n%s", args, code, out)
		}
	}
	b.control = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		http.Error(w, `{"detail":"refused"}`, http.StatusForbidden)
		return true
	}
	if code, env, out := fold(t, "--undo", "old"); code != output.Blocked || env.Error == nil || env.Error.Resume != "backsight projects fold --undo old" || aliasesOf(t, home)["old"] != "new" {
		t.Errorf("not recorded: exit %d, aliases %v\n%s", code, aliasesOf(t, home), out)
	}
}

// An undo here of an alias the record knows otherwise (another PC folded
// the project elsewhere) leaves that PC's fold.
func TestProjectsFoldUndoLeavesAnotherPCsFold(t *testing.T) {
	home, _, _ := foldEnv(t)
	otherPCFolds(t, home, "old", "third")
	appendConfig(t, home, "[projects]\naliases = { \"old\" = \"new\" }")
	if code, _, out := fold(t, "--undo", "old"); code != output.OK || len(aliasesOf(t, home)) != 0 {
		t.Errorf("exit %d, aliases %v\n%s", code, aliasesOf(t, home), out)
	}
	if f := retain.FoldMap(recordOf(t, home)); f["old"] != "third" {
		t.Errorf("record %v", f)
	}
}

// Doctor's commands, run one after the other as it gives them, settle
// aliases that contradict the record, then those it does not hold,
// config.toml loading at each step.
func TestDoctorsFoldCommandsCanBeRun(t *testing.T) {
	home, _, _ := foldEnv(t)
	otherPCFolds(t, home, "old", "new")
	appendConfig(t, home, "[projects]\naliases = { \"new\" = \"old\", \"x\" = \"old\" }")
	for _, about := range []string{"on another PC", "x into new is not recorded"} {
		_, checks := doctorChecks(t)
		c := checks["projects-foldable"]
		if c.Status != doctor.Warn || !strings.Contains(c.Detail, about) {
			t.Fatalf("want a warning saying %q: %+v", about, c)
		}
		for _, cmd := range strings.Split(c.Fix, ", then ") {
			args, ok := strings.CutPrefix(cmd, "backsight ")
			if !ok {
				t.Fatalf("not a command: %q in %q", cmd, c.Fix)
			}
			if code, out, errOut := run(t, strings.Fields(args)...); code != output.OK {
				t.Fatalf("%s: exit %d\n%s%s", cmd, code, out, errOut)
			}
		}
	}
	if a := aliasesOf(t, home); !maps.Equal(a, map[string]string{"old": "new", "x": "new"}) {
		t.Errorf("aliases %v", a)
	}
	if _, checks := doctorChecks(t); checks["projects-foldable"].Status == doctor.Warn {
		t.Errorf("after: %+v", checks["projects-foldable"])
	}
}

// Another PC records folds during this PC's backup: new into old, then
// old into third. The record is read again before anything is written, so
// this PC's fold is refused, nothing moved, no alias, the record whole.
func TestAFoldRecordedDuringTheBackupStopsThisOne(t *testing.T) {
	for name, pairs := range map[string][]string{"a cycle": {"new", "old"}, "folded on": {"new", "old", "old", "third"}, "the same project elsewhere": {"old", "third"}, "the target folded": {"new", "third"}} {
		t.Run(name, func(t *testing.T) {
			home, b, dk := foldEnv(t)
			var once sync.Once
			dk.onCall = func(line string) {
				if strings.Contains(line, "pg_dump") {
					once.Do(func() { otherPCFolds(t, home, pairs...) })
				}
			}
			code, env, out := fold(t, "old", "--into", "new")
			if code != output.Usage || env.Error == nil || !strings.Contains(env.Error.Message, "on another PC") || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 {
				t.Errorf("exit %d, patches %v, aliases %v\n%s", code, b.patches, aliasesOf(t, home), out)
			}
			if f := recordOf(t, home); slices.ContainsFunc(f, func(f retain.Fold) bool { return f.From == "old" && f.Into == "new" }) {
				t.Errorf("record %+v", f)
			}
		})
	}
}

// What changed on this PC during the backup is refused again under the
// lock: the target excluded, or folded by a hand edit; nothing is written.
func TestProjectsFoldRefusesAgainUnderTheLock(t *testing.T) {
	for name, extra := range map[string]string{"excluded": "[privacy]\nexclude_paths = [\"~/src/new\"]", "folded": "[projects]\naliases = { \"new\" = \"third\" }"} {
		t.Run(name, func(t *testing.T) {
			home, b, dk := foldEnv(t)
			mkdir(t, home, "src", "new")
			var once sync.Once
			dk.onCall = func(line string) {
				if strings.Contains(line, "pg_dump") {
					once.Do(func() { appendConfig(t, home, extra) })
				}
			}
			code, env, out := fold(t, "old", "--into", "new")
			if code == output.OK || env.Error == nil || !strings.Contains(env.Error.Message, "nothing was changed") || len(b.patches) != 0 || aliasesOf(t, home)["old"] != "" || len(recordOf(t, home)) != 0 {
				t.Errorf("exit %d, patches %v, record %+v\n%s", code, b.patches, recordOf(t, home), out)
			}
		})
	}
}

// config.toml edited between the read under the lock and the write of the
// alias is not overwritten: the run exits 40 before any move, and the same
// command finishes it.
func TestProjectsFoldNeverOverwritesAConfigEditedMeanwhile(t *testing.T) {
	home, b, _ := foldEnv(t)
	var once sync.Once
	b.control = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost { // the record is written, the alias not yet
			once.Do(func() { appendConfig(t, home, "[recall]\nfamilies = true") })
		}
		return false
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Partial || env.Data.Action != "partial" || len(b.patches) != 0 || len(aliasesOf(t, home)) != 0 || env.Error == nil || env.Error.Resume != "backsight projects fold old --into new" {
		t.Fatalf("exit %d, patches %v\n%s", code, b.patches, out)
	}
	if raw, _ := os.ReadFile(pathsOf(home).ConfigFile()); !strings.Contains(string(raw), "families = true") {
		t.Error("the edit made meanwhile is lost")
	}
	if code, env, out := fold(t, "old", "--into", "new"); code != output.OK || len(env.Data.Moved) != 3 || aliasesOf(t, home)["old"] != "new" {
		t.Errorf("the same command again: exit %d\n%s", code, out)
	}
}

// A damaged record is named by doctor with the fold that repairs it; a
// re-attribution and the daily job stop before any backup, the cause left
// for doctor; that fold then writes it again from this PC's copy and
// aliases, and all is well.
func TestADamagedFoldRecordIsRepairedByAFold(t *testing.T) {
	home, b, dk := foldEnv(t)
	otherPCFolds(t, home, "theirs", "shop")
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("fold: exit %d\n%s", code, out)
	}
	putRecord(t, home, `[{"from":"old","into":"new"},{"from":"new","into":"old"}]`)
	calls, patches := len(dk.calls), len(b.patches)
	if code, out, errOut := run(t, "retain", "reattribute"); code != output.Blocked || !strings.Contains(out+errOut, "is damaged") || !strings.Contains(out+errOut, "backsight projects fold old --into new") {
		t.Errorf("reattribute: exit %d\n%s%s", code, out, errOut)
	}
	_, checks := doctorChecks(t)
	if c := checks["projects-foldable"]; c.Status != doctor.Warn || !strings.Contains(c.Detail, "is damaged") || !strings.Contains(c.Fix, "backsight projects fold old --into new") {
		t.Errorf("doctor: %+v", c)
	}
	if st, ok, err := retain.LoadReattributionStatus(pathsOf(home).State); !ok || err != nil || !strings.Contains(st.Skipped, "is damaged") {
		t.Errorf("the cause left for doctor: %+v %v", st, err)
	}
	if len(dk.calls) != calls {
		t.Errorf("a backup for nothing: %q", dk.calls[calls:])
	}
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK || len(b.patches) != patches {
		t.Errorf("repair: exit %d\n%s", code, out)
	}
	if f := retain.FoldMap(recordOf(t, home)); !maps.Equal(f, map[string]string{"old": "new", "theirs": "shop"}) {
		t.Errorf("repaired record %v", f)
	}
	if _, checks := doctorChecks(t); strings.Contains(checks["projects-foldable"].Detail, "damaged") {
		t.Errorf("doctor after: %+v", checks["projects-foldable"])
	}
}

// The daily job does not verify its backup (a throwaway restore) for a
// re-attribution a damaged record stops.
func TestMaintainStopsBeforeVerifyingForADamagedRecord(t *testing.T) {
	home, _, dk := foldEnv(t)
	putRecord(t, home, "nope")
	code, out, errOut := run(t, "jobs", "maintain")
	if code != output.OK || !strings.Contains(out, "re-attribution skipped") || !strings.Contains(out, "is damaged") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
	if slices.ContainsFunc(dk.calls, func(c string) bool { return strings.HasPrefix(c, "exec backsight-verify-") }) {
		t.Errorf("a backup verified for nothing: %q", dk.calls)
	}
	if st, _, _ := retain.LoadReattributionStatus(pathsOf(home).State); !strings.Contains(st.Skipped, "is damaged") {
		t.Errorf("status %+v", st)
	}
}

// A control bank that is not backsight's is not believed: its record
// folds nothing here, and is never written over.
func TestAForeignControlBankIsNotBelieved(t *testing.T) {
	home, b, dk := foldEnv(t)
	b.control = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, retain.FoldsDocument) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": retain.FoldsDocument, "document_metadata": map[string]string{"folds": `[{"from":"old","into":"theirs"}]`}})
			return true
		}
		return false
	}
	// the bank exists under another name
	cfg, _ := config.Load(pathsOf(home).ConfigFile(), pathsOf(home), home)
	if err := clientOf(t, cfg).CreateBank(t.Context(), retain.ControlBank(cfg.Server.Bank), "my notes", ""); err != nil {
		t.Fatal(err)
	}
	code, env, out := fold(t, "old", "--into", "new")
	if code != output.Blocked || env.Error == nil || !strings.Contains(env.Error.Message, "is not backsight's") || len(b.patches) != 0 || len(dk.calls) != 0 || len(aliasesOf(t, home)) != 0 {
		t.Errorf("exit %d\n%s", code, out)
	}
	_, checks := doctorChecks(t)
	if c := checks["projects-foldable"]; c.Status != doctor.Warn || !strings.Contains(c.Detail, "is not backsight's") || strings.Contains(c.Detail, "theirs") {
		t.Errorf("doctor: %+v", c)
	}
}

// What no move reaches (a fact without a document, and the observation
// built on it) is kept in this PC's copy of the record, for doctor, and
// still known after the server's record is read again.
func TestAFoldRemembersWhatItLeft(t *testing.T) {
	home, b, _ := foldEnv(t)
	b.mems = append(b.mems, foldMem{ID: "lone", Type: "world", Tags: []string{"project:old"}}, foldMem{ID: "obs-lone", Type: "observation", Tags: []string{"project:old"}, Sources: []string{"lone"}})
	if code, _, out := fold(t, "old", "--into", "new"); code != output.OK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	left := func() int {
		d := pathsOf(home)
		cfg, _ := config.Load(d.ConfigFile(), d, home)
		f := retain.LoadFolds(d.State, retain.SendsTarget(d, cfg))
		i := slices.IndexFunc(f, func(f retain.Fold) bool { return f.From == "old" })
		if i < 0 {
			t.Fatalf("copy %+v", f)
		}
		return f[i].Left
	}
	if n := left(); n != 2 {
		t.Errorf("left %d, want 2", n)
	}
	if code, out, errOut := run(t, "retain", "reattribute", "--plan"); code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if n := left(); n != 2 {
		t.Errorf("after a re-attribution: left %d, want 2", n)
	}
	if code, _, out := fold(t, "third", "--into", "new"); code != output.OK {
		t.Fatalf("another fold: exit %d\n%s", code, out)
	}
	if n := left(); n != 2 {
		t.Errorf("after another fold: left %d, want 2", n)
	}
	if f := recordOf(t, home); len(f) != 2 || f[0].Left != 0 {
		t.Errorf("this PC's count went to the server: %+v", f)
	}
}
