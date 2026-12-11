package doctor

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
)

// projects-foldable names a quiet project whose distinctive names are
// mostly an active project's, never one still active, one sharing little,
// one sharing only common names, nor the transverse pool; and a folded
// project still holding memories. Info only.
func TestFoldableNamesRetiredProjectsAndLeftovers(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	d := paths.Dirs{State: t.TempDir()}
	day := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	idx := recall.Index{BuiltAt: now, Names: map[string][]recall.ProjectCount{}, Known: []recall.ProjectInfo{
		{Name: "new", Memories: 900, Last: day(1)},
		{Name: "old", Memories: 50, Last: day(40)},
		{Name: "side", Memories: 50, Last: day(40)},
		{Name: "fresh", Memories: 50, Last: day(2)},
		{Name: "common", Memories: 50, Last: day(40)},
		{Name: ".claude", Memories: 80, Last: day(40)},
		{Name: "gone", Memories: 4, Last: day(3)},
		{Name: "a", Memories: 10, Last: day(1)},
	}}
	name := func(n string, projects ...string) {
		for _, p := range projects {
			idx.Names[n] = append(idx.Names[n], recall.ProjectCount{Project: p, Count: 3})
		}
	}
	for i := range 12 {
		switch {
		case i < 10:
			name(fmt.Sprintf("shared%d", i), "new", "old", "fresh")
		default:
			name(fmt.Sprintf("old%d", i), "old")
		}
		if i < 3 {
			name(fmt.Sprintf("side%d", i), "side", "new")
		} else {
			name(fmt.Sprintf("side%d", i), "side")
		}
		name(fmt.Sprintf("pool%d", i), ".claude", "new")
		// named in five projects: says nothing
		name(fmt.Sprintf("common%d", i), "common", "new", "a", "side", "fresh")
	}
	name("fresh-only", "fresh")
	if err := idx.Save(d.EntitiesFile()); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default(d, "/home/u")
	cfg.Projects.Aliases = map[string]string{"gone": "new"}
	c := checkFoldable(d, cfg, nil, false, nil, recorded, now)
	if c.Status != Info || c.Summary != "2 project(s) may be folded into another one" {
		t.Fatalf("%+v", c)
	}
	for _, want := range []string{"old (50 memories, quiet since 2026-10-31) shares 83% of its names with new", "gone, folded into new on this PC, still holds 4 memories"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("detail %q lacks %q", c.Detail, want)
		}
	}
	for _, not := range []string{"side", "fresh", "common", ".claude"} {
		if strings.Contains(c.Detail, not+" (") {
			t.Errorf("named %s: %q", not, c.Detail)
		}
	}
	if !strings.Contains(c.Fix, "backsight projects fold old --into new --plan") || !strings.Contains(c.Fix, "backsight projects fold gone --into new (on each PC") {
		t.Errorf("fix %q", c.Fix)
	}
	// the fold done everywhere: nothing to say
	idx.Known = idx.Known[:1]
	_ = idx.Save(d.EntitiesFile())
	if c := checkFoldable(d, cfg, nil, false, nil, recorded, now); c.Status != OK {
		t.Errorf("after: %+v", c)
	}
	if c := checkFoldable(paths.Dirs{State: filepath.Join(t.TempDir(), "none")}, cfg, nil, false, nil, recorded, now); c.Status != OK || !strings.Contains(c.Summary, "no project index yet") {
		t.Errorf("no index: %+v", c)
	}
}

// recorded: no project is kept out of memory; keptOutOnly: p alone is.
func recorded(string) (string, bool) { return "", false }
func keptOutOnly(p string) func(string) (string, bool) {
	return func(q string) (string, bool) {
		if q == p {
			return "its disk is not there", false
		}
		return "", false
	}
}

// A fold recorded on the server and missing here, one undone there and
// still in force here, an alias into a project kept out of memory on this
// PC and a record that cannot be used each warn with the command to run,
// the names quoted for the shell.
func TestFoldableWarnsOfAFoldNotInForceHere(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	d := paths.Dirs{State: t.TempDir()}
	cfg := config.Default(d, t.TempDir())
	warns := func(name string, folds []retain.Fold, bad error, keptOut func(string) (string, bool), detail, fix string) {
		t.Helper()
		c := checkFoldable(d, cfg, folds, false, bad, keptOut, now)
		if c.Status != Warn || !strings.Contains(c.Detail, detail) || !strings.Contains(c.Fix, fix) {
			t.Errorf("%s: %+v", name, c)
		}
	}
	folds := []retain.Fold{{From: "old $(x)", Into: "new", At: now.Add(-time.Hour)}}
	warns("missing alias", folds, nil, recorded, "project old $(x) was folded into new on another PC", "backsight projects fold 'old $(x)' --into new")
	cfg.Projects.Aliases = map[string]string{"old $(x)": "new"}
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); c.Status == Warn {
		t.Errorf("alias in force: %+v", c)
	}
	warns("kept out", folds, nil, keptOutOnly("new"), "folded into new, kept out of memory on this PC (its disk is not there): nothing of old $(x) is sent from here", "backsight projects fold --undo 'old $(x)'")
	warns("in doubt", folds, nil, func(p string) (string, bool) { return map[string]string{"new": "a namesake is"}[p], true }, "kept out of memory on this PC (a namesake is): maybe not for good, so what old $(x) sends waits on this PC", "let new be recorded again")
	warns("damaged", nil, &retain.FoldsDamaged{Reason: "no list"}, recorded, "is damaged: no list", "backsight projects fold 'old $(x)' --into new")
	warns("foreign", nil, &retain.ForeignBank{Bank: "b-control", Reason: "its name is x"}, recorded, "b-control is not backsight's", "server.bank")
	folds[0].Undone = true
	warns("undone", folds, nil, recorded, "was undone on another PC", "backsight projects fold --undo 'old $(x)'")
	cfg.Projects.Aliases = nil
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); c.Status == Warn {
		t.Errorf("undone everywhere: %+v", c)
	}
	// undone, then folded elsewhere: one fold to make
	folds = append(folds, retain.Fold{From: "old $(x)", Into: "third", At: now})
	cfg.Projects.Aliases = map[string]string{"old $(x)": "new"}
	if c := checkFoldable(d, cfg, folds, true, nil, recorded, now); c.Fix != "backsight projects fold --undo 'old $(x)', then backsight projects fold 'old $(x)' --into third" {
		t.Errorf("undone, then folded elsewhere: %+v", c)
	}
	cfg.Projects.Aliases = nil
	warns("damaged, no alias", nil, &retain.FoldsDamaged{Reason: "no list"}, recorded, "is damaged", "on a PC that made it")
}

// An alias the server's record does not hold (written by hand) warns with
// the fold that records it, only when that record was read.
func TestFoldableWarnsOfAnAliasNotRecorded(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	d := paths.Dirs{State: t.TempDir()}
	cfg := config.Default(d, t.TempDir())
	cfg.Projects.Aliases = map[string]string{"old": "new", "older": "new"}
	folds := []retain.Fold{{From: "old", Into: "new", At: now}}
	if c := checkFoldable(d, cfg, folds, true, nil, recorded, now); c.Status != Warn || c.Fix != "backsight projects fold older --into new" {
		t.Errorf("%+v", c)
	}
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); c.Status != OK {
		t.Errorf("a record not read: %+v", c)
	}
	if c := checkFoldable(d, cfg, append(folds, retain.Fold{From: "older", Into: "new", At: now}), true, nil, recorded, now); c.Status != OK {
		t.Errorf("recorded: %+v", c)
	}
}

// A folded project's leftovers are reported only once the index was
// built after the fold, and those no move reaches point to forget; a
// project kept out of memory is never offered to fold, nor as a target.
func TestFoldableLeftoversAndKeptOutProjects(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	home := t.TempDir()
	d := paths.Dirs{State: filepath.Join(home, "state")}
	day := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	idx := recall.Index{BuiltAt: now.Add(-2 * time.Hour), Names: map[string][]recall.ProjectCount{}, Known: []recall.ProjectInfo{
		{Name: "new", Memories: 900, Last: day(1)},
		{Name: "gone", Memories: 4, Last: day(3)},
		{Name: "quiet", Memories: 50, Last: day(40)},
	}}
	for i := range 10 {
		n := fmt.Sprintf("shared%d", i)
		idx.Names[n] = []recall.ProjectCount{{Project: "new", Count: 3}, {Project: "quiet", Count: 3}}
	}
	save := func() {
		t.Helper()
		if err := idx.Save(d.EntitiesFile()); err != nil {
			t.Fatal(err)
		}
	}
	save()
	cfg := config.Default(d, home)
	cfg.Projects.Aliases = map[string]string{"gone": "new"}
	folds := []retain.Fold{{From: "gone", Into: "new", At: now.Add(-time.Hour), Left: 4}}
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); strings.Contains(c.Detail, "gone") {
		t.Errorf("an index built before the fold: %+v", c)
	}
	idx.BuiltAt = now
	save()
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); !strings.Contains(c.Detail, "gone, folded into new, keeps 4 memories no move reaches") ||
		!strings.Contains(c.Fix, "backsight forget --project gone --plan") || strings.Contains(c.Fix, "projects fold gone") {
		t.Errorf("leftovers no move reaches: %+v", c)
	}
	folds[0].Left = 3
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); !strings.Contains(c.Fix, "backsight projects fold gone --into new (on each PC") {
		t.Errorf("leftovers a move reaches: %+v", c)
	}
	if c := checkFoldable(d, cfg, folds, false, nil, recorded, now); !strings.Contains(c.Fix, "backsight projects fold quiet --into new --plan") {
		t.Fatalf("not set up: %+v", c)
	}
	cfg.Projects.Aliases = nil
	for _, out := range []string{"quiet", "new"} {
		if c := checkFoldable(d, cfg, nil, false, nil, keptOutOnly(out), now); c.Status == Warn || strings.Contains(c.Fix, "projects fold quiet") {
			t.Errorf("%s kept out, still offered: %+v", out, c)
		}
	}
}

// doctor only gives commands this PC accepts, never a line to write by
// hand: a project folded twice is settled by the second fold alone, an
// alias here that contradicts the fold is undone first, and a project
// kept out of memory here asks nothing.
func TestFoldableGivesCommandsThisPCAccepts(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	d := paths.Dirs{State: t.TempDir()}
	cfg := config.Default(d, t.TempDir())
	for name, c := range map[string]struct {
		aliases map[string]string
		folds   []retain.Fold
		fix     string
	}{
		"folded into what was folded on": {map[string]string{"old": "mid"}, []retain.Fold{{From: "mid", Into: "third", At: now}, {From: "old", Into: "third", At: now}},
			"backsight projects fold mid --into third"},
		"folded into another project here": {map[string]string{"old": "other"}, []retain.Fold{{From: "old", Into: "third", At: now}},
			"backsight projects fold --undo old, then backsight projects fold old --into third"},
		"folded the other way here": {map[string]string{"third": "old"}, []retain.Fold{{From: "old", Into: "third", At: now}},
			"backsight projects fold --undo third, then backsight projects fold old --into third"},
		"both folded elsewhere here": {map[string]string{"old": "x", "third": "y"}, []retain.Fold{{From: "old", Into: "third", At: now}},
			"backsight projects fold --undo old, then backsight projects fold --undo third, then backsight projects fold old --into third"},
	} {
		cfg.Projects.Aliases = c.aliases
		if got := checkFoldable(d, cfg, c.folds, false, nil, recorded, now); got.Status != Warn || got.Fix != c.fix {
			t.Errorf("%s: %+v", name, got)
		}
	}
	cfg.Projects.Aliases = nil
	for _, out := range []string{"old", "third"} {
		if c := checkFoldable(d, cfg, []retain.Fold{{From: "old", Into: "third", At: now}}, false, nil, keptOutOnly(out), now); c.Status == Warn {
			t.Errorf("%s kept out here: %+v", out, c)
		}
	}
}
