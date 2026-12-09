package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
)

// The open items of the briefing pages, checked in jobs tick (decision
// 0096 §6): each line of a page's Open items naming a pull request, an
// issue or a release goes through the states check's run (each GitHub
// item once per run, within its budget); the verdicts are kept per page
// (state.BriefingCheck), which the SessionStart hook reads to drop the
// lines GitHub contradicts on every item. Never in a hook.

// briefingCheckTotals is what the check of the pages found, for the
// tick's telemetry: pages checked, open-item lines, those naming an item
// and checked, those contradicted on every item.
type briefingCheckTotals struct {
	Pages, Lines, Checked, Contradicted int
}

// checkBriefingPages checks the open items of every briefing page of the
// bank through c (the run's checker) and records each page's verdicts at
// at; a page the server no longer has loses its record. A listing that
// fails checks nothing this run and is the error, which the run records;
// errGHAuth stops the run.
func checkBriefingPages(ctx context.Context, d paths.Dirs, cfg config.Config, cl *hindsight.Client, c *statesChecker, at time.Time) (briefingCheckTotals, error) {
	var t briefingCheckTotals
	if briefingFor(cfg) != "model" {
		return t, nil
	}
	models, err := cl.MentalModels(ctx, cfg.Server.Bank)
	if err != nil {
		return t, fmt.Errorf("listing the briefing pages: %w", err)
	}
	var pages []string
	for _, m := range models {
		if !strings.HasPrefix(m.ID, briefingModelPrefix) {
			continue
		}
		pages = append(pages, m.ID)
		rec, err := checkBriefingPage(c, m, at)
		if err != nil {
			return t, err
		}
		if state.SaveBriefingCheck(d, rec) == nil {
			t.Pages++
			t.Lines, t.Checked, t.Contradicted = t.Lines+rec.Lines, t.Checked+rec.Checked, t.Contradicted+len(rec.Contradicted)
		}
	}
	state.PruneBriefingChecks(d, pages)
	return t, nil
}

// checkBriefingPage is GitHub's verdict on each of m's open-item lines,
// each wrapped as a memory of the page's project written when the page
// was (an item created after it cannot be the one it names).
func checkBriefingPage(c *statesChecker, m hindsight.MentalModel, at time.Time) (state.BriefingCheck, error) {
	open := splitPage(m.Content).open
	rec := state.BriefingCheck{Page: m.ID, RefreshedAt: m.LastRefreshedAt, At: at, Lines: len(open), Skipped: map[string]int{}}
	written, _ := time.Parse(time.RFC3339Nano, m.LastRefreshedAt)
	for _, line := range open {
		v, checkable, err := c.openItem(hindsight.Memory{ID: m.ID, Text: line, Tags: m.Tags, MentionedAt: written})
		switch {
		case err != nil:
			return rec, err
		case !checkable:
			continue
		}
		rec.Checked++
		switch {
		case v.skip != "":
			rec.Skipped[v.skip]++
		case v.open:
			rec.StillOpen++
		default:
			l := state.BriefingCheckLine{Line: state.BriefingLineKey(line), Items: []state.StatesItem{}}
			for _, r := range v.refs {
				l.Items = append(l.Items, state.StatesItem{Ref: r.Ref, State: r.State, At: r.At, Release: r.Release})
			}
			rec.Contradicted = append(rec.Contradicted, l)
		}
	}
	return rec, nil
}
