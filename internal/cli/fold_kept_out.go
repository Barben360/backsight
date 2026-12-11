package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/telemetry"
)

// keptOutWhy says why nothing may be sent to a project from this PC, "" when
// it may, and whether that is in doubt (retain.Attributor.JudgeProject,
// judged once per project). Asked where something is
// written, never on a hook's path: it may run git and reads the attribution
// record.
func keptOutWhy(d paths.Dirs, home string, cfg config.Config) func(string) (string, bool) {
	res := project.New(home, cfg.Projects.Transverse) // the directories' own names
	var mu sync.Mutex
	type answer struct {
		why   string
		doubt bool
	}
	judged := map[string]answer{}
	return func(p string) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		a, ok := judged[p]
		if !ok {
			a.why, a.doubt = attributor(d, cfg, res).JudgeProject(p, d.FamiliesFile())
			judged[p] = a
		}
		return a.why, a.doubt
	}
}

// foldKeptOut says why what is sent under a folded project's name stays on
// this PC: the project it was folded into is kept out, or may be
// (keptOutWhy). Any other name never is, that project's own included:
// its work is judged by its directory, as without a fold.
func foldKeptOut(d paths.Dirs, home string, cfg config.Config) func(string) (string, bool) {
	kept := keptOutWhy(d, home, cfg)
	return func(name string) (string, bool) {
		into := cfg.Projects.Canonical(name)
		if into == name {
			return "", false
		}
		return kept(into)
	}
}

// foldedNoteRefusal refuses a note for project proj ("": cwd's) folded
// into one kept out of memory.
func foldedNoteRefusal(d paths.Dirs, home string, cfg config.Config, cwd, proj string) error {
	if len(cfg.Projects.Aliases) == 0 {
		return nil
	}
	if proj == "" {
		proj = project.New(home, cfg.Projects.Transverse).Project(cwd)
	}
	if why, _ := foldKeptOut(d, home, cfg)(proj); why != "" {
		return refuse(telemetry.StoreReasonExcluded, &output.Error{Code: output.Blocked, Message: fmt.Sprintf(retain.RefusedFold, safeProject(proj), safeProject(cfg.Projects.Canonical(proj)), why)})
	}
	return nil
}

// foldedOutText says project proj is kept out through its fold.
func foldedOutText(cfg config.Config, proj, why string) string {
	return "project " + safeProject(proj) + " is folded into " + safeProject(cfg.Projects.Canonical(proj)) + ", kept out of memory on this PC (" + why + ")"
}

// foldsRecordError is a record of folds this PC read and cannot use:
// damaged, or in a control bank that is not backsight's.
type foldsRecordError struct{ out *output.Error }

func (e *foldsRecordError) Error() string { return e.out.Message }
func (e *foldsRecordError) Unwrap() error { return e.out }

// readFolds loads the folds the server records into fl, and keeps this
// PC's copy of them: a plan never undoes one nor goes against it.
func readFolds(ctx context.Context, fl *retain.Flusher, d paths.Dirs, cfg config.Config) error {
	folds, err := retain.ReadFolds(ctx, fl.Client, cfg.Server.Bank)
	var damaged *retain.FoldsDamaged
	var foreign *retain.ForeignBank
	switch {
	case errors.As(err, &damaged):
		return &foldsRecordError{&output.Error{Code: output.Blocked, Message: err.Error() + ": nothing was changed; " + doctor.RepairFolds(cfg.Projects.Aliases)}}
	case errors.As(err, &foreign):
		return &foldsRecordError{&output.Error{Code: output.Blocked, Message: "the folds recorded on the server are not read: " + err.Error() + "; nothing was changed"}}
	case err != nil:
		return blocked(fmt.Errorf("the folds recorded on the server cannot be read: %w", err))
	}
	fl.Folds = folds
	saveFolds(d, cfg, folds)
	return nil
}

// saveFolds keeps this PC's copy of the folds the server records, with
// what its own folds left.
func saveFolds(d paths.Dirs, cfg config.Config, folds []retain.Fold) {
	target := retain.SendsTarget(d, cfg)
	_ = retain.SaveFolds(d.State, target, retain.WithLeft(folds, retain.LoadFolds(d.State, target)))
}

// foldMoved says whether a fold put project own's documents under to: an
// alias here, or one the server records, undone since or not (what it
// moved stays). A record that cannot be read: what this PC knows of it.
func foldMoved(ctx context.Context, cl *hindsight.Client, d paths.Dirs, cfg config.Config) func(own, to string) bool {
	folds, err := retain.ReadFolds(ctx, cl, cfg.Server.Bank)
	if err != nil {
		folds = localFolds(d, cfg)
	}
	return func(own, to string) bool {
		return canonicalProject(cfg, own) == canonicalProject(cfg, to) ||
			slices.ContainsFunc(folds, func(f retain.Fold) bool { return f.From == own && f.Into == to })
	}
}
