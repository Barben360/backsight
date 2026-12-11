package doctor

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/shellword"
)

// The projects-foldable check (decision 0098 §3): a project quiet for
// foldQuiet, with at least foldMinMemories memories, whose distinctive
// names (named in at most foldMaxSpread projects; at least foldMinNames of
// them) are at least foldShare also names of one project active within
// foldQuiet.
const (
	foldQuiet       = 30 * 24 * time.Hour
	foldMinMemories = recall.ListMinMemories
	foldMaxSpread   = 3
	foldMinNames    = 10
	foldShare       = 0.6
)

// checkFoldable names, from the local entity index, the projects that
// look retired into another one, and the folded projects
// (projects.aliases) that still hold memories: Info, folding is the
// user's call. It warns when a fold recorded on the server (folds, read
// by the caller) is missing here, or still in force here though undone
// there, when that record cannot be used (bad), and when an alias folds a
// project into one kept out of memory on this PC: nothing of the folded
// one is sent. Once none of that is left, also when an alias here is not in the
// record (read: folds is the server's, not this PC's copy): the other PCs
// are not told of it. keptOut says why nothing may be sent to a project, ""
// when it may, and whether that is in doubt.
func checkFoldable(d paths.Dirs, cfg config.Config, folds []retain.Fold, read bool, bad error, keptOut func(string) (why string, doubt bool), now time.Time) Check {
	c := Check{ID: "projects-foldable", Status: OK}
	isOut := func(p string) bool { why, _ := keptOut(p); return why != "" }
	var warns, warnFixes []string
	warn := func(fix, format string, a ...any) {
		warns, warnFixes = append(warns, fmt.Sprintf(format, a...)), append(warnFixes, fix)
	}
	if bad != nil {
		fix := "make sure this PC's server is the one you share, then rename the bank server.bank names in config.toml"
		if errors.As(bad, new(*retain.FoldsDamaged)) {
			fix = RepairFolds(cfg.Projects.Aliases)
		}
		warn(fix, "the folds recorded on the server are not used: %v", bad)
	}
	aliases, recorded := cfg.Projects.Aliases, retain.FoldMap(folds)
	for _, f := range folds {
		here, at := aliases[f.From], f.At.Format("2006-01-02")
		switch {
		case f.Undone:
			if here == f.Into && recorded[f.From] == "" { // else folded again since, below
				c.Projects = append(c.Projects, f.From, f.Into)
				warn(retain.UndoFoldCommand(f.From), "the fold of %s into %s was undone on another PC, not on this one, which still sends %s as %s", f.From, f.Into, f.From, f.Into)
			}
		case here == f.Into:
		case here != "" && recorded[here] == f.Into:
			// folding here into f.Into, named on its own, moves f.From too
		case isOut(f.From) || isOut(f.Into):
			// kept out of memory here: the fold would be refused
		default:
			// An alias here that contradicts the fold is undone first: the
			// fold would be refused, and a line written by hand could chain.
			why, fix := "which still sends it as "+f.From, ""
			if here != "" {
				why, fix = "which folds it into "+here, retain.UndoFoldCommand(f.From)+", then "
			}
			if to := aliases[f.Into]; to != "" {
				why, fix = why+" and "+f.Into+" into "+to, fix+retain.UndoFoldCommand(f.Into)+", then "
			}
			c.Projects = append(c.Projects, f.From, f.Into)
			warn(fix+retain.FoldCommand(f.From, f.Into), "project %s was folded into %s on another PC (%s), not on this one, %s", f.From, f.Into, at, why)
		}
	}
	for _, from := range slices.Sorted(maps.Keys(aliases)) {
		to := aliases[from]
		if why, doubt := keptOut(to); why != "" {
			then := "nothing of " + from + " is sent from here"
			if doubt {
				then = "maybe not for good, so what " + from + " sends waits on this PC"
			}
			c.Projects = append(c.Projects, from, to)
			warn("let "+to+" be recorded again, or run "+retain.UndoFoldCommand(from),
				"%s is folded into %s, kept out of memory on this PC (%s): %s", from, to, why, then)
		}
	}
	if read && len(warns) == 0 {
		for _, from := range slices.Sorted(maps.Keys(aliases)) {
			if recorded[from] == "" {
				warn(retain.FoldCommand(from, aliases[from]), "the alias of %s into %s is not recorded on the server, so the other PCs do not know of it", from, aliases[from])
			}
		}
	}
	if len(warns) > 0 {
		c.Status = Warn
		c.Summary = fmt.Sprintf("%d problem(s) with the folded projects on this PC", len(warns))
		c.Detail = strings.Join(warns, "; ")
		c.Fix = strings.Join(warnFixes, "; ")
		return c
	}
	idx, err := recall.LoadIndex(d.EntitiesFile())
	if err != nil || len(idx.Known) == 0 {
		c.Summary = "no project index yet: the jobs build it once a day"
		return c
	}
	pool := func(p string) bool {
		return p == config.TransverseKeyword || slices.Contains(cfg.Projects.Transverse, p)
	}
	names := map[string]map[string]bool{} // project → its distinctive names
	for name, pcs := range idx.Names {
		if len(pcs) > foldMaxSpread {
			continue // docker, github: says nothing about one project
		}
		for _, pc := range pcs {
			if names[pc.Project] == nil {
				names[pc.Project] = map[string]bool{}
			}
			names[pc.Project][name] = true
		}
	}
	quiet := func(p recall.ProjectInfo) bool { return !p.Last.IsZero() && now.Sub(p.Last) >= foldQuiet }
	var lines, fixes []string
	for _, p := range idx.Known {
		if to, folded := cfg.Projects.Aliases[p.Name]; folded {
			i := slices.IndexFunc(folds, func(f retain.Fold) bool { return f.From == p.Name && f.Into == to })
			switch {
			case p.Memories == 0:
			case i >= 0 && idx.BuiltAt.Before(folds[i].At):
				// counted before the fold: the next index tells
			case i >= 0 && folds[i].Both > 0 && p.Memories <= folds[i].Left+folds[i].Both:
				c.Projects = append(c.Projects, p.Name, to)
				lines = append(lines, fmt.Sprintf("%s, folded into %s, keeps %d memories a fold leaves (from documents tagged with both projects, or without a document, and their observations)", p.Name, to, p.Memories))
				fixes = append(fixes, retain.FoldCommand(p.Name, to)+" --plan (it names the documents tagged with both projects: which one each belongs to is yours to say)")
			case i >= 0 && p.Memories <= folds[i].Left:
				c.Projects = append(c.Projects, p.Name)
				lines = append(lines, fmt.Sprintf("%s, folded into %s, keeps %d memories no move reaches (facts without a document, and their observations)", p.Name, to, p.Memories))
				fixes = append(fixes, "backsight forget --project "+shellword.Word(p.Name)+" --plan (they are retired there, not moved)")
			default:
				c.Projects = append(c.Projects, p.Name, to)
				lines = append(lines, fmt.Sprintf("%s, folded into %s on this PC, still holds %d memories (sent by a PC without the alias, or a fold that stopped)", p.Name, to, p.Memories))
				fixes = append(fixes, retain.FoldCommand(p.Name, to)+" (on each PC that shares the server)")
			}
			continue
		}
		if pool(p.Name) || !quiet(p) || p.Memories < foldMinMemories || len(names[p.Name]) < foldMinNames || isOut(p.Name) {
			continue
		}
		best, share, size := "", 0.0, 0 // a tie goes to the bigger project
		for _, q := range idx.Known {
			if q.Name == p.Name || pool(q.Name) || q.Last.IsZero() || quiet(q) {
				continue
			}
			if _, folded := cfg.Projects.Aliases[q.Name]; folded {
				continue
			}
			shared := 0
			for n := range names[p.Name] {
				if names[q.Name][n] {
					shared++
				}
			}
			if s := float64(shared) / float64(len(names[p.Name])); (s > share || (s == share && s > 0 && q.Memories > size)) && !isOut(q.Name) {
				best, share, size = q.Name, s, q.Memories
			}
		}
		if best == "" || share < foldShare {
			continue
		}
		c.Projects = append(c.Projects, p.Name, best)
		lines = append(lines, fmt.Sprintf("%s (%d memories, quiet since %s) shares %.0f%% of its names with %s", p.Name, p.Memories, p.Last.Format("2006-01-02"), share*100, best))
		fixes = append(fixes, retain.FoldCommand(p.Name, best)+" --plan")
	}
	if len(lines) == 0 {
		c.Summary = fmt.Sprintf("no project looks retired into another one (%d project(s) in the index)", len(idx.Known))
		return c
	}
	c.Status = Info
	c.Summary = fmt.Sprintf("%d project(s) may be folded into another one", len(lines))
	c.Detail = strings.Join(lines, "; ")
	c.Fix = "if a project was renamed, merged or retired, move its memories where its copies can merge: " + strings.Join(fixes, "; ") + ". The plan shows what moves and what it costs"
	return c
}

// RepairFolds says how to write a damaged record of folds again: any fold
// does, from what its PC knows (retain.LocalFolds).
func RepairFolds(aliases map[string]string) string {
	for _, from := range slices.Sorted(maps.Keys(aliases)) {
		return "run " + retain.FoldCommand(from, aliases[from]) + ", which writes the record again from what this PC knows"
	}
	return "run one of your backsight projects fold commands again on a PC that made it, which writes the record again from what that PC knows"
}
