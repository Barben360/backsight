package retain

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/shellword"
	"github.com/Barben360/backsight/internal/state"
)

// FoldsDocument records, in the bank's control bank, the folds projects
// fold made (decision 0098 §2): a PC without the alias reads it in its
// re-attribution, which never moves a document back into a project
// folded elsewhere, in its re-sends, and in doctor, which tells it to run
// the fold too. Never read on a hook's path.
const FoldsDocument = "backsight:folds"

// Fold is one project folded into another. A record holds one in force at
// most for a project, and every undone one, whose documents stayed.
type Fold struct {
	From string    `json:"from"`
	Into string    `json:"into"`
	At   time.Time `json:"at"`
	// Undone: the fold is no longer in force (projects fold --undo). Kept
	// so that what it moved stays where it is, and the other PCs hear it.
	Undone bool `json:"undone,omitempty"`
	// Left: the memories of From no move reaches (no document, and the
	// observations built on them) when this PC's fold ended; this PC's
	// copy only (FoldsFile).
	Left int `json:"left,omitempty"`
	// Both: the facts of documents tagged with both projects then, which a
	// fold leaves to the user; this PC's copy only, as Left.
	Both int `json:"both,omitempty"`
}

// FoldsDamaged is a record of folds the server holds that cannot be
// trusted: not a list of folds, or one no fold of backsight's writes. The
// next fold writes it again (RecordFold). A server that does not answer is
// another error.
type FoldsDamaged struct{ Reason string }

func (e *FoldsDamaged) Error() string { return FoldsDocument + " is damaged: " + e.Reason }

// FoldConflict refuses a fold the aliases or the record say otherwise of.
type FoldConflict string

func (e FoldConflict) Error() string { return string(e) }

// CheckFold refuses to fold from into into when folded (a PC's aliases, or
// the folds recorded on the server) says otherwise: into folded into a
// project, from included (a cycle), or from folded into another one.
// where says whose fold it is.
func CheckFold(folded map[string]string, from, into, where string) error {
	to, intoFolded := folded[into]
	other, fromFolded := folded[from]
	switch {
	case intoFolded && to == from:
		return FoldConflict(into + " was folded into " + from + where + ": folding " + from + " into it would make a cycle")
	case intoFolded:
		return FoldConflict(into + " was folded into " + to + where + ": fold " + from + " into " + to)
	case fromFolded && other != into:
		return FoldConflict(from + " was folded into " + other + " already" + where)
	}
	return nil
}

// FoldCommand is the command that folds from into into, its names quoted
// for the shell (they may come from the server).
func FoldCommand(from, into string) string {
	return "backsight projects fold " + shellword.Word(from) + " --into " + shellword.Word(into)
}

// UndoFoldCommand is the command that undoes the fold of from.
func UndoFoldCommand(from string) string {
	return "backsight projects fold --undo " + shellword.Word(from)
}

// checkFolds says what makes folds a record no fold writes: a name that is
// none, a project folded twice or into itself, a fold into one folded too.
func checkFolds(folds []Fold) error {
	seen := map[[2]string]bool{}
	active := FoldMap(folds)
	for _, f := range folds {
		pair := [2]string{f.From, f.Into}
		switch {
		case !config.ProjectName(f.From) || !config.ProjectName(f.Into):
			return &FoldsDamaged{fmt.Sprintf("%q into %q: not two project names", f.From, f.Into)}
		case f.From == f.Into:
			return &FoldsDamaged{fmt.Sprintf("%q is folded into itself", f.From)}
		case seen[pair] || !f.Undone && active[f.From] != f.Into:
			return &FoldsDamaged{fmt.Sprintf("%q is folded twice", f.From)}
		case !f.Undone && active[f.Into] != "":
			return &FoldsDamaged{fmt.Sprintf("%q is folded into %q, which is folded into %q", f.From, f.Into, active[f.Into])}
		}
		seen[pair] = true
	}
	return nil
}

// ReadFolds reads the folds recorded for bank: none without a control
// bank or a record. *FoldsDamaged: a record that cannot be trusted;
// *ForeignBank: one in a control bank that is not backsight's.
func ReadFolds(ctx context.Context, cl *hindsight.Client, bank string) ([]Fold, error) {
	doc, err := cl.GetDocument(ctx, ControlBank(bank), FoldsDocument)
	var apiErr *hindsight.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
		return nil, nil
	case err != nil:
		return nil, errors.New(errSummary(err))
	}
	if _, _, err := OwnedControl(ctx, cl, bank); err != nil {
		return nil, err
	}
	var folds []Fold
	if err := json.Unmarshal([]byte(doc.Metadata["folds"]), &folds); err != nil {
		return nil, &FoldsDamaged{err.Error()}
	}
	return folds, checkFolds(folds)
}

// LocalFolds is the folds this PC knows, its copy of the record and its
// aliases: what a damaged record is written again from. An entry of the
// copy its aliases contradict is left out.
func LocalFolds(copied []Fold, aliases map[string]string, at time.Time) []Fold {
	var out []Fold
	for _, from := range slices.Sorted(maps.Keys(aliases)) {
		out = append(out, Fold{From: from, Into: aliases[from], At: at.UTC()})
	}
	for _, f := range copied {
		if next := append(slices.Clone(out), f); checkFolds(next) == nil {
			out = next
		}
	}
	return out
}

// MergeFold is folds with from folded into into at at. One into from now
// goes into into: the aliases stay flat, and what an undone fold moved to
// from goes along. changed: folds did not say so already.
func MergeFold(folds []Fold, from, into string, at time.Time) ([]Fold, bool) {
	out, changed := []Fold{}, true
	for _, f := range folds {
		if f.From == from && f.Into == into && !f.Undone {
			at, changed = f.At, false
		}
		if f.Into == from {
			f.Into = into
		}
		// back in its own project, or the fold being made
		if f.From != f.Into && (f.From != from || f.Into != into) {
			out = append(out, f)
		}
	}
	out = append(out, Fold{From: from, Into: into, At: at.UTC()})
	slices.SortFunc(out, func(a, b Fold) int {
		undone := map[bool]int{true: 1}
		return cmp.Or(strings.Compare(a.From, b.From), strings.Compare(a.Into, b.Into), undone[a.Undone]-undone[b.Undone])
	})
	return slices.CompactFunc(out, func(a, b Fold) bool { return a.From == b.From && a.Into == b.Into }), changed
}

// RecordFold records on the server that from was folded into into at at,
// unless it says so already, and returns the folds recorded. The record is
// read again here and a fold it contradicts refused (FoldConflict): another
// PC may have written since the caller looked. mine replaces a damaged one
// (LocalFolds).
func RecordFold(ctx context.Context, cl *hindsight.Client, bank, from, into string, at time.Time, mine []Fold) ([]Fold, error) {
	return updateFolds(ctx, cl, bank, mine, func(folds []Fold) ([]Fold, bool, error) {
		if err := CheckFold(FoldMap(folds), from, into, " on another PC"); err != nil {
			return nil, false, err
		}
		out, changed := MergeFold(folds, from, into, at)
		return out, changed, nil
	})
}

// UndoFold records on the server that the fold of from into into is
// undone, an alias written by hand (never recorded) included, and returns
// the folds recorded.
func UndoFold(ctx context.Context, cl *hindsight.Client, bank, from, into string, at time.Time, mine []Fold) ([]Fold, error) {
	return updateFolds(ctx, cl, bank, mine, func(folds []Fold) ([]Fold, bool, error) {
		out := slices.Clone(folds)
		i := slices.IndexFunc(out, func(f Fold) bool { return f.From == from && f.Into == into })
		if i < 0 {
			return append(out, Fold{From: from, Into: into, At: at.UTC(), Undone: true}), true, nil
		}
		changed := !out[i].Undone
		out[i].Undone = true
		return out, changed, nil
	})
}

func updateFolds(ctx context.Context, cl *hindsight.Client, bank string, mine []Fold, edit func([]Fold) ([]Fold, bool, error)) ([]Fold, error) {
	folds, err := ReadFolds(ctx, cl, bank)
	damaged := (*FoldsDamaged)(nil)
	if errors.As(err, &damaged) {
		folds = mine
	} else if err != nil {
		return nil, err
	}
	folds, changed, err := edit(folds)
	if err == nil {
		err = checkFolds(folds) // never written damaged
	}
	if err != nil || (!changed && damaged == nil) {
		return folds, err
	}
	shared := slices.Clone(folds)
	var lines []string
	for i, f := range folds {
		shared[i].Left, shared[i].Both = 0, 0 // this PC's
		lines = append(lines, "project "+f.From+" folded into "+f.Into+" ("+f.At.Format("2006-01-02")+map[bool]string{true: ", undone"}[f.Undone]+")")
	}
	raw, err := json.Marshal(shared)
	if err != nil {
		return nil, err
	}
	return folds, WriteControlDocument(ctx, cl, bank, FoldsDocument, strings.Join(lines, "\n"), map[string]string{"folds": string(raw)})
}

// FoldMap is the folds in force as projects.aliases reads: from → into.
func FoldMap(folds []Fold) map[string]string {
	m := map[string]string{}
	for _, f := range folds {
		if !f.Undone {
			m[f.From] = f.Into
		}
	}
	return m
}

// SendsTarget names the server and bank this PC sends to: the id of the
// server this client joined (the one the foreign-server guard checks),
// else the configured address.
func SendsTarget(d paths.Dirs, cfg config.Config) string {
	server := "url " + cfg.Server.URL
	if st, err := state.Load(d.StateFile()); err == nil && cfg.Server.Mode == "remote" && st.RemoteServer != nil && st.RemoteServer.ID != "" {
		server = "id " + st.RemoteServer.ID
	}
	return server + " bank " + cfg.Server.Bank
}

// FoldsFile is this PC's copy of the folds (ReadFolds) of the server and
// bank it names (SendsTarget), with what each of its own folds left
// (Fold.Left): doctor reads it when the server does not answer.
func FoldsFile(state string) string { return filepath.Join(state, "folds.json") }

type foldsCopy struct {
	Target string `json:"target"`
	Folds  []Fold `json:"folds"`
}

// LoadFolds reads FoldsFile: none when it does not exist, cannot be read
// or is another server's or bank's.
func LoadFolds(state, target string) []Fold {
	raw, err := os.ReadFile(FoldsFile(state))
	var c foldsCopy
	if err != nil || json.Unmarshal(raw, &c) != nil || c.Target != target || checkFolds(c.Folds) != nil {
		return nil
	}
	return c.Folds
}

// SaveFolds writes folds, target's, to FoldsFile.
func SaveFolds(state, target string, folds []Fold) error {
	raw, err := json.MarshalIndent(foldsCopy{target, folds}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.MkdirPrivate(state); err != nil {
		return err
	}
	return fsutil.WritePrivate(FoldsFile(state), append(raw, '\n'))
}

// WithLeft is folds, the server's, with what mine (this PC's copy) says
// each of them left.
func WithLeft(folds, mine []Fold) []Fold {
	out := slices.Clone(folds)
	for i := range out {
		if j := slices.IndexFunc(mine, func(m Fold) bool { return m.From == out[i].From && m.Into == out[i].Into }); j >= 0 {
			out[i].Left, out[i].Both = mine[j].Left, mine[j].Both
		}
	}
	return out
}
