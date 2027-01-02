package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
)

type foldFlags struct {
	from, into        string
	undo              string // the folded project whose fold is undone
	plan              bool
	allowSubscription bool
	allowPreview      bool
	answers           []string
}

// resume is the command that runs this fold again, its answers kept.
func (f foldFlags) resume() string {
	if f.undo != "" {
		return retain.UndoFoldCommand(f.undo)
	}
	cmd := retain.FoldCommand(f.from, f.into)
	if f.allowSubscription {
		cmd += " --allow-subscription"
	}
	if f.allowPreview {
		cmd += " --allow-preview"
	}
	for _, a := range f.answers {
		cmd += " --answer " + resumeWord(a)
	}
	return cmd
}

// foldDoc is one document a fold moves, with its raw facts.
type foldDoc struct {
	ID    string `json:"id"`
	Facts int    `json:"facts"`
}

type foldResult struct {
	From string `json:"from"`
	Into string `json:"into"`
	Bank string `json:"bank"`
	// Action: planned | nothing | aliased | folded | partial | undone
	Action    string       `json:"action"`
	Documents []foldDoc    `json:"documents"`
	Memories  memoryCounts `json:"memories"`
	// NoDocument: raw facts of from with no document, which no re-tag
	// reaches: they stay under from (forget --project retires them).
	NoDocument int `json:"no_document,omitempty"`
	// Both: the documents tagged with both projects, which backsight never
	// sends: left as they are, for the user to settle.
	Both []foldDoc `json:"both,omitempty"`
	// Consolidation: what consolidating the moved facts again costs.
	Consolidation retain.Estimate `json:"consolidation"`
	// Aliases: projects.aliases once the fold is done; AliasChanged when
	// this run writes (or, planned, would write) it.
	Aliases      map[string]string `json:"aliases"`
	AliasChanged bool              `json:"alias_changed"`
	// FirstAlias: the alias written is config.toml's first, which an older
	// backsight refuses to load (the text says so, once).
	FirstAlias bool     `json:"first_alias,omitempty"`
	Backup     string   `json:"backup,omitempty"` // the verified archive taken first
	Moved      []string `json:"moved"`
	Failed     []string `json:"failed,omitempty"`  // "<document>: <why>"
	Arrived    []string `json:"arrived,omitempty"` // tagged from after the moves: a re-run moves them
	// ObservationsLeft: observations still tagged from after the moves
	// (drawn from facts with no document, or not yet dropped).
	ObservationsLeft int `json:"observations_left,omitempty"`
	// Undo: the run is projects fold --undo.
	Undo bool   `json:"undo,omitempty"`
	Note string `json:"note,omitempty"`
}

func newProjectsFoldCmd(e *env) *cobra.Command {
	var f foldFlags
	cmd := &cobra.Command{
		Use:   "fold <old> --into <new> | --undo <old>",
		Short: "Move every memory of a retired or renamed project into another, and keep its name as an alias",
		Long: `Re-tags in place every document of project <old> (notes, reports and other
PCs' documents included) to project <new>, with no extraction: the server then
consolidates the moved memories again in <new>, where copies can merge. The
plan gives the documents, the memories and that cost. A verified backup comes
first, and the moves run under the maintenance lock.
It also writes projects.aliases in config.toml, so that what this PC sends
later under <old> goes to <new>. Run it once on each PC that shares the
server. Running it again finishes a fold that stopped, else does nothing.
--undo <old> removes the alias and takes the fold out of force: what this PC
sends under <old> keeps that name again, and what was moved stays in <new>.`,
		Args: usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			run := runFold
			switch undo := cmd.Flags().Changed("undo"); {
			case undo && (len(args) > 0 || f.into != "" || f.undo == ""):
				return &output.Error{Code: output.Usage, Message: "--undo takes the folded project's name, and goes without --into or another name"}
			case undo:
				run = runUndoFold
			case len(args) == 0:
				return &output.Error{Code: output.Usage, Message: "name the project to fold: backsight projects fold <old> --into <new>"}
			default:
				f.from = args[0]
			}
			res, err := run(cmd.Context(), f)
			return e.report("projects fold", res, func() string { return foldText(res) }, err)
		},
	}
	cmd.Flags().StringVar(&f.into, "into", "", "the project to fold it into")
	cmd.Flags().StringVar(&f.undo, "undo", "", "undo the fold of this project: its alias goes, what was moved stays")
	cmd.Flags().BoolVar(&f.plan, "plan", false, "list what would move and what it would cost, change nothing")
	cmd.Flags().StringArrayVar(&f.answers, "answer", nil, "answer a question: backup=done (a remote server, backed up on its host)")
	cmd.Flags().BoolVar(&f.allowSubscription, "allow-subscription", false, "with the claude-code provider, let the server's work after the moves use your Claude subscription")
	cmd.Flags().BoolVar(&f.allowPreview, "allow-preview", false, "with a Mistral Public Preview model, let the moves run on the current acknowledged scope")
	return cmd
}

// runFold is projects fold (decision 0098): refusals, the plan, then a
// verified backup, the maintenance lock, the record, the alias and the
// moves.
func runFold(ctx context.Context, f foldFlags) (foldResult, error) {
	res := foldResult{From: f.from, Into: f.into, Action: "planned", Documents: []foldDoc{}, Moved: []string{}}
	answers, err := parseAnswers(f.answers, "")
	if err != nil {
		return res, err
	}
	for k, v := range answers {
		if k != "backup" || v != "done" {
			return res, &output.Error{Code: output.Usage, Message: fmt.Sprintf("%s=%s: projects fold asks backup=done only", k, v)}
		}
	}
	d, home, err := machine()
	if err != nil {
		return res, err
	}
	generation := sendsGeneration(d) // before the config it goes with
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return res, err
	}
	sendsConfigLoaded()
	if err := foldRefusal(d, home, cfg, f.from, f.into); err != nil {
		return res, err
	}
	res.Aliases, res.AliasChanged = foldAliases(cfg.Projects.Aliases, f.from, f.into)
	res.FirstAlias = res.AliasChanged && len(cfg.Projects.Aliases) == 0
	if res.AliasChanged {
		// The edit, dry: a config.toml it cannot edit (aliases written by
		// hand as a table of their own) fails here, before any backup.
		raw, _, _, err := configNow(d, home)
		if err != nil {
			return res, err
		}
		if _, err := editAliases(d, home, raw, res.Aliases); err != nil {
			return res, err
		}
	}
	var previewScope *consentpkg.Record
	if !f.plan {
		previewScope, err = requirePreviewBulk(d, cfg, f.allowPreview, f.resume())
		if err != nil {
			return res, err
		}
	}
	fl, err := newFlusher(d, home, cfg, sec, generation, false, previewScope)
	if err != nil {
		return res, err
	}
	res.Bank = cfg.Server.Bank
	prices := retain.PricesForLLM(cfg.LLM)
	// The folds recorded on the server by every PC (decision 0098 §2): one
	// that says otherwise refuses this fold, as this PC's aliases do, and a
	// run that finds this fold unrecorded records it.
	folds, damaged, err := foldsOrMine(ctx, fl, d, cfg)
	if err != nil {
		return res, err
	}
	if err := retain.CheckFold(retain.FoldMap(folds), f.from, f.into, " on another PC"); err != nil {
		return res, conflictError(err)
	}
	first, err := foldPlan(ctx, fl.Client, cfg.Server.Bank, f.from, prices, &res)
	if err != nil || f.plan {
		return res, err
	}
	if _, unrecorded := retain.MergeFold(folds, f.from, f.into, now()); len(first) == 0 && !res.AliasChanged && !unrecorded && !damaged {
		res.Action = "nothing"
		saveFolds(d, cfg, folds)
		keepLeft(d, cfg, res, res.NoDocument+res.Memories.Observation)
		return res, nil
	}
	if err := otherServerRefusal(d, cfg); err != nil {
		return res, err
	}
	if len(first) > 0 {
		// The moves make the server consolidate again: on a subscription
		// that is the user's to allow, as for retain reattribute.
		if cfg.LLM.Provider == "claude-code" && !f.allowSubscription {
			return res, &output.Error{Code: output.NeedsUser, Resume: f.resume() + " --allow-subscription",
				Message: "the moves make the server consolidate the moved memories again, which the claude-code provider runs on your Claude subscription: add --allow-subscription to go on; nothing was changed"}
		}
		reconcile(ctx, fl)
		if err := fl.FoldGuard(); err != nil {
			return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
		}
		if res.Backup, err = verifiedBackup(ctx, d, cfg, "projects fold", f.resume(), answers["backup"] == "done"); err != nil {
			return res, err
		}
	}
	l, note, err := acquireMaintenance(d, "projects fold")
	if err != nil {
		return res, err
	}
	defer func() { _ = l.Release() }()
	res.Note = note
	if err := fl.FoldGuard(); err != nil {
		return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	// Under the lock, config.toml as it is now: an alias another edit wrote
	// since the first read is kept, a fold it made impossible refused, and
	// the write goes out only if the file is still what this read saw.
	raw, sha, current, err := configNow(d, home)
	if err != nil {
		return res, err
	}
	if err := foldRefusal(d, home, current, f.from, f.into); err != nil {
		return res, err
	}
	// The record first, read again: another PC's fold it contradicts stops
	// this one with nothing changed, and a PC without the alias never
	// moves back what this one moves.
	if folds, err = retain.RecordFold(ctx, fl.Client, cfg.Server.Bank, f.from, f.into, now(), localFolds(d, current)); err != nil {
		if conflict := conflictError(err); conflict != nil {
			return res, conflict
		}
		return res, &output.Error{Code: output.Blocked, Resume: f.resume(),
			Message: "recording the fold on the server failed (" + err.Error() + "), so nothing was moved and no alias written: run the same command again"}
	}
	saveFolds(d, cfg, folds)
	// Then the alias: from now on nothing this PC sends lands under the
	// old name, and a run stopped below is finished by the same command.
	res.Aliases, res.AliasChanged = foldAliases(current.Projects.Aliases, f.from, f.into)
	if res.FirstAlias = res.AliasChanged && len(current.Projects.Aliases) == 0; res.AliasChanged {
		if err := writeAliases(d, home, raw, sha, res.Aliases); err != nil {
			return aliasNotWritten(res, f, err)
		}
	}
	// Under the lock the listing is the server's now. Only what the first
	// listing held is moved, which the backup holds: a document arrived
	// since waits for the same command, which backs it up first.
	docs, err := foldPlan(ctx, fl.Client, cfg.Server.Bank, f.from, prices, &res)
	if err != nil {
		res.Action = "partial"
		return res, &output.Error{Code: output.Partial, Resume: f.resume(),
			Message: "the fold is recorded and the alias written, but nothing is moved yet: listing the documents failed (" + err.Error() + "): run the same command again to finish"}
	}
	docs = slices.DeleteFunc(docs, func(doc hindsight.DocumentItem) bool {
		return !slices.ContainsFunc(first, func(d hindsight.DocumentItem) bool { return d.ID == doc.ID })
	})
	for _, doc := range docs {
		if err := fl.ApplyRetag(ctx, retain.FoldRetag(doc, f.from, f.into), doc.Tags); err != nil {
			res.Failed = append(res.Failed, doc.ID+": "+err.Error())
			continue
		}
		res.Moved = append(res.Moved, doc.ID)
	}
	res, err = finishFold(ctx, fl.Client, cfg.Server.Bank, f, docs, res)
	keepLeft(d, cfg, res, res.NoDocument+res.ObservationsLeft)
	return res, err
}

// keepLeft keeps in this PC's copy of the folds what the fold of res
// leaves under the old name, so that doctor tells it from a leftover a
// later send made: left, the memories no move reaches (retain.Fold.Left),
// and apart the facts of res.Both, as doctor points to forget for the
// first, which would take the others from the new project too.
func keepLeft(d paths.Dirs, cfg config.Config, res foldResult, left int) {
	target := retain.SendsTarget(d, cfg)
	folds := retain.LoadFolds(d.State, target)
	for i := range folds {
		if folds[i].From == res.From && folds[i].Into == res.Into {
			folds[i].Left, folds[i].Both = left, 0
			for _, doc := range res.Both {
				folds[i].Both += doc.Facts
			}
		}
	}
	_ = retain.SaveFolds(d.State, target, folds)
}

// foldsOrMine reads the folds recorded on the server; damaged: the record
// cannot be used, and what this PC knows stands for it until this run
// writes it again.
func foldsOrMine(ctx context.Context, fl *retain.Flusher, d paths.Dirs, cfg config.Config) (folds []retain.Fold, damaged bool, err error) {
	folds, err = retain.ReadFolds(ctx, fl.Client, cfg.Server.Bank)
	var bad *retain.FoldsDamaged
	if errors.As(err, &bad) {
		return localFolds(d, cfg), true, nil
	}
	if err != nil {
		return nil, false, blocked(fmt.Errorf("the folds recorded on the server cannot be read, nothing was changed: %w", err))
	}
	return folds, false, nil
}

// localFolds is the folds this PC knows (retain.LocalFolds).
func localFolds(d paths.Dirs, cfg config.Config) []retain.Fold {
	return retain.LocalFolds(retain.LoadFolds(d.State, retain.SendsTarget(d, cfg)), cfg.Projects.Aliases, now())
}

// conflictError is err, a refused fold, as a usage error; nil for another.
func conflictError(err error) error {
	var c retain.FoldConflict
	if !errors.As(err, &c) {
		return nil
	}
	return &output.Error{Code: output.Usage, Message: c.Error() + ": nothing was changed"}
}

// aliasNotWritten: the record is written, config.toml is not.
func aliasNotWritten(res foldResult, f foldFlags, err error) (foldResult, error) {
	res.Action = "partial"
	return res, &output.Error{Code: output.Partial, Resume: f.resume(),
		Message: "recorded on the server, but projects.aliases is not written: " + err.Error() + ": run the same command again"}
}

// runUndoFold is projects fold --undo: the record's fold is no longer in
// force, then the alias goes. Nothing is moved, so no backup is taken. The
// record keeps the fold as undone: a re-attribution leaves what it moved
// where it is, and doctor tells the other PCs.
func runUndoFold(ctx context.Context, f foldFlags) (foldResult, error) {
	res := foldResult{From: f.undo, Action: "planned", Undo: true, Documents: []foldDoc{}, Moved: []string{}}
	if len(f.answers) > 0 || f.allowSubscription || f.allowPreview {
		return res, &output.Error{Code: output.Usage, Message: "--undo moves nothing and asks nothing: it takes --plan only"}
	}
	d, home, err := machine()
	if err != nil {
		return res, err
	}
	generation := sendsGeneration(d)
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return res, err
	}
	sendsConfigLoaded()
	fl, err := newFlusher(d, home, cfg, sec, generation, false)
	if err != nil {
		return res, err
	}
	res.Bank = cfg.Server.Bank
	folds, _, err := foldsOrMine(ctx, fl, d, cfg)
	if err != nil {
		return res, err
	}
	alias := cfg.Projects.Aliases[f.undo]
	recorded := retain.FoldMap(folds)[f.undo]
	if res.Into = alias; alias == "" {
		res.Into = recorded
	}
	if res.Into == "" {
		return res, &output.Error{Code: output.Usage, Message: "project " + f.undo + " is not folded: nothing was changed"}
	}
	res.Aliases = maps.Clone(cfg.Projects.Aliases)
	delete(res.Aliases, f.undo)
	res.AliasChanged = alias != ""
	if f.plan {
		return res, nil
	}
	if err := otherServerRefusal(d, cfg); err != nil {
		return res, err
	}
	l, note, err := acquireMaintenance(d, "projects fold")
	if err != nil {
		return res, err
	}
	defer func() { _ = l.Release() }()
	res.Note = note
	if err := fl.FoldGuard(); err != nil {
		return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	raw, sha, current, err := configNow(d, home)
	if err != nil {
		return res, err
	}
	if folds, err = retain.UndoFold(ctx, fl.Client, cfg.Server.Bank, f.undo, res.Into, now(), localFolds(d, current)); err != nil {
		return res, &output.Error{Code: output.Blocked, Resume: f.resume(),
			Message: "recording the undo on the server failed (" + err.Error() + "), so nothing was changed: run the same command again"}
	}
	saveFolds(d, cfg, folds)
	res.Aliases = maps.Clone(current.Projects.Aliases)
	_, res.AliasChanged = res.Aliases[f.undo]
	delete(res.Aliases, f.undo)
	if res.AliasChanged {
		if err := writeAliases(d, home, raw, sha, res.Aliases); err != nil {
			return aliasNotWritten(res, f, err)
		}
	}
	res.Action = "undone"
	return res, nil
}

// foldRefusal refuses a fold that is not a rename between two projects of
// this PC's memory: bad names, the same project, the transverse pool, a
// project kept out of memory here, or one that would chain the aliases.
func foldRefusal(d paths.Dirs, home string, cfg config.Config, from, into string) error {
	usage := func(msg string) error {
		return &output.Error{Code: output.Usage, Message: msg + ": nothing was changed"}
	}
	switch {
	case into == "":
		return usage("--into needs the project to fold " + from + " into")
	case !config.ProjectName(from) || !config.ProjectName(into):
		return usage("a project name is one line of 1 to 64 characters, no control characters")
	case from == into:
		return usage("project " + from + " cannot be folded into itself")
	}
	for _, p := range []string{from, into} {
		if isPool(cfg, p) {
			return usage(p + " is the transverse pool, which every project shows: it is never folded nor folded into")
		}
	}
	// The names as written, not through the aliases: a directory of the
	// folded project is still its own when kept out.
	kept := keptOutWhy(d, home, cfg)
	for _, p := range []string{from, into} {
		if why, _ := kept(p); why != "" {
			return &output.Error{Code: output.Blocked, Message: "project " + p + " is kept out of memory on this PC (" + why + "): nothing was changed"}
		}
	}
	if err := retain.CheckFold(cfg.Projects.Aliases, from, into, ""); err != nil {
		return conflictError(err)
	}
	return nil
}

// foldAliases is aliases once from is folded into into: from → into, and
// every project folded into from now folded into into (flat, decision
// 0098); changed when that differs from aliases.
func foldAliases(aliases map[string]string, from, into string) (map[string]string, bool) {
	out := maps.Clone(aliases)
	if out == nil {
		out = map[string]string{}
	}
	for k, v := range out {
		if v == from {
			out[k] = into
		}
	}
	out[from] = into
	return out, !maps.Equal(out, aliases)
}

// configNow reads config.toml, with the hash of what it read.
func configNow(d paths.Dirs, home string) ([]byte, string, config.Config, error) {
	raw, sha, err := fsutil.ReadHashed(d.ConfigFile())
	if err != nil {
		return nil, "", config.Config{}, blocked(err)
	}
	cfg, err := config.Parse(raw, d.ConfigFile(), d, home)
	if err != nil {
		return nil, "", cfg, blocked(err)
	}
	return raw, sha, cfg, nil
}

// editAliases is config.toml (raw) with projects.aliases set, editing that
// one line (the user's comments and layout kept), refused when it cannot
// or the result would not load.
func editAliases(d paths.Dirs, home string, raw []byte, aliases map[string]string) ([]byte, error) {
	out, err := config.SetProjectAliases(raw, aliases)
	if err != nil {
		return nil, &output.Error{Code: output.Usage, Message: err.Error() + "; nothing was changed"}
	}
	if _, err := config.Parse(out, d.ConfigFile(), d, home); err != nil {
		return nil, &output.Error{Code: output.Usage, Message: "the edited config would not load: " + err.Error() + "; nothing was changed"}
	}
	return out, nil
}

// writeAliases writes raw, config.toml as read with hash sha, with
// projects.aliases set, only when the file did not change since.
func writeAliases(d paths.Dirs, home string, raw []byte, sha string, aliases map[string]string) error {
	path := d.ConfigFile()
	out, err := editAliases(d, home, raw, aliases)
	if err != nil {
		return err
	}
	if err := fsutil.ReplaceIfUnchanged(path, out, 0o600, sha); err != nil {
		return blocked(fmt.Errorf("config.toml could not be written, nothing was changed: %w", err))
	}
	return nil
}

// foldPlan lists the documents tagged from and counts the memories of
// from (raw facts by document, observations, those no re-tag reaches),
// with what consolidating the moved facts again costs.
func foldPlan(ctx context.Context, cl *hindsight.Client, bank, from string, prices retain.Prices, res *foldResult) ([]hindsight.DocumentItem, error) {
	docs, err := cl.TaggedDocumentsSince(ctx, bank, time.Unix(0, 0), "project:"+from)
	if err != nil {
		return nil, blocked(err)
	}
	sel, err := selectProject(ctx, cl, bank, from, "", false)
	if err != nil {
		return nil, blocked(err)
	}
	perDoc := map[string]int{}
	res.Memories, res.NoDocument = memoryCounts{Observation: len(sel.obs), Forgotten: sel.archived}, 0
	moved := 0
	for _, m := range sel.facts {
		if m.Type == "experience" {
			res.Memories.Experience++
		} else {
			res.Memories.World++
		}
		if m.DocumentID == "" {
			res.NoDocument++
			continue
		}
		perDoc[m.DocumentID]++
	}
	slices.SortFunc(docs, func(a, b hindsight.DocumentItem) int { return strings.Compare(a.ID, b.ID) })
	res.Documents, res.Both = make([]foldDoc, 0, len(docs)), nil
	docs = slices.DeleteFunc(docs, func(doc hindsight.DocumentItem) bool {
		both := slices.Contains(doc.Tags, "project:"+res.Into)
		if both {
			res.Both = append(res.Both, foldDoc{ID: doc.ID, Facts: perDoc[doc.ID]})
		}
		return both
	})
	for _, doc := range docs {
		res.Documents = append(res.Documents, foldDoc{ID: doc.ID, Facts: perDoc[doc.ID]})
		moved += perDoc[doc.ID]
	}
	res.Consolidation = retain.EstimateConsolidation(int64(moved), prices)
	return docs, nil
}

// finishFold lists from again after the moves: a document still there
// failed or arrived meanwhile (a retain queued before the lock, another
// PC), and the run exits 40 so the same command moves it.
func finishFold(ctx context.Context, cl *hindsight.Client, bank string, f foldFlags, docs []hindsight.DocumentItem, res foldResult) (foldResult, error) {
	res.Action = "folded"
	if len(docs) == 0 {
		res.Action = "aliased"
	}
	left, err := cl.TaggedDocumentsSince(ctx, bank, time.Unix(0, 0), "project:"+f.from)
	if err != nil {
		res.Action = "partial"
		return res, &output.Error{Code: output.Partial, Resume: f.resume(), Message: "moved, but listing what is left failed: " + err.Error() + ": run the same command again to check"}
	}
	for _, doc := range left {
		if slices.ContainsFunc(res.Both, func(d foldDoc) bool { return d.ID == doc.ID }) {
			continue
		}
		if slices.Contains(res.Moved, doc.ID) || !slices.ContainsFunc(docs, func(d hindsight.DocumentItem) bool { return d.ID == doc.ID }) {
			res.Arrived = append(res.Arrived, doc.ID)
		}
	}
	_ = cl.EachTagged(ctx, bank, "observation", "", "project:"+f.from, func(hindsight.Memory) error {
		res.ObservationsLeft++
		return nil
	})
	if len(res.Failed) > 0 || len(res.Arrived) > 0 {
		res.Action = "partial"
		var why []string
		if len(res.Failed) > 0 {
			why = append(why, fmt.Sprintf("%d move(s) failed (%s)", len(res.Failed), strings.Join(res.Failed, "; ")))
		}
		if len(res.Arrived) > 0 {
			why = append(why, fmt.Sprintf("%d document(s) of %s arrived meanwhile", len(res.Arrived), f.from))
		}
		return res, &output.Error{Code: output.Partial, Resume: f.resume(), Message: strings.Join(why, ", ") + ": run the same command again to finish"}
	}
	return res, nil
}

func foldText(r foldResult) string {
	if r.Undo {
		return undoneFoldText(r)
	}
	var b strings.Builder
	from, into := safeProject(r.From), safeProject(r.Into)
	m := r.Memories
	fmt.Fprintf(&b, "project %s (bank %s): %d document(s); %d world, %d experience, %d observation(s)\n", from, r.Bank, len(r.Documents), m.World, m.Experience, m.Observation)
	verb := map[bool]string{true: "would move", false: "moved"}[r.Action == "planned"]
	for _, doc := range r.Documents {
		if r.Action == "planned" || slices.Contains(r.Moved, doc.ID) {
			fmt.Fprintf(&b, "%s %s (%d fact(s)): %s → %s (in place, no extraction)\n", verb, doc.ID, doc.Facts, from, into)
		}
	}
	if len(r.Documents) > 0 {
		fmt.Fprintf(&b, "consolidating the moved facts again in %s: %s\n", into, estimateText(r.Consolidation))
	}
	if r.NoDocument > 0 {
		fmt.Fprintf(&b, "%d fact(s) with no document cannot be moved: they stay under %s", r.NoDocument, from)
		if len(r.Both) == 0 { // else it would retire those of both projects
			fmt.Fprintf(&b, " (backsight forget --project %s retires them)", from)
		}
		b.WriteString("\n")
	}
	for _, doc := range r.Both {
		fmt.Fprintf(&b, "%s (%d fact(s)) carries both projects' tags, which backsight never writes: left as it is\n", doc.ID, doc.Facts)
	}
	if r.AliasChanged {
		w := map[bool]string{true: "would write", false: "wrote"}[r.Action == "planned"]
		keys := slices.Sorted(maps.Keys(r.Aliases))
		pairs := make([]string, len(keys))
		for i, k := range keys {
			pairs[i] = safeProject(k) + " → " + safeProject(r.Aliases[k])
		}
		fmt.Fprintf(&b, "%s projects.aliases: %s (what this PC sends under %s goes to %s)\n", w, strings.Join(pairs, ", "), from, into)
	}
	if r.FirstAlias {
		b.WriteString("an older backsight release refuses a config.toml with projects.aliases: remove that line before installing one\n")
	}
	if r.Backup != "" {
		fmt.Fprintf(&b, "verified backup %s\n", r.Backup)
	}
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "failed %s\n", f)
	}
	for _, a := range r.Arrived {
		fmt.Fprintf(&b, "still under %s: %s\n", from, a)
	}
	if r.ObservationsLeft > 0 {
		fmt.Fprintf(&b, "%d observation(s) still under %s\n", r.ObservationsLeft, from)
	}
	if r.Note != "" {
		b.WriteString(r.Note + "\n")
	}
	switch r.Action {
	case "nothing":
		fmt.Fprintf(&b, "nothing to fold: %s holds no document to move and is folded into %s already\n", from, into)
	case "folded", "aliased":
		fmt.Fprintf(&b, "done: run the same command on each other PC that shares this server, so it sends under %s too\n", into)
	}
	return b.String()
}

func undoneFoldText(r foldResult) string {
	from, into := safeProject(r.From), safeProject(r.Into)
	done := r.Action == "undone"
	var b strings.Builder
	if r.AliasChanged {
		fmt.Fprintf(&b, "%s %s → %s from projects.aliases: what this PC sends under %s keeps that name\n", map[bool]string{true: "removed", false: "would remove"}[done], from, into, from)
	}
	fmt.Fprintf(&b, "what the fold moved stays in %s\n", into)
	if r.Note != "" {
		b.WriteString(r.Note + "\n")
	}
	if done {
		fmt.Fprintf(&b, "done: run the same command on each other PC that has the alias. To have every memory under %s instead: %s --plan\n", from, retain.FoldCommand(r.Into, r.From))
	}
	return b.String()
}
