package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

// The states check in jobs tick (decision 0096 §4, issue 368): memory
// states' check, run by the tick on its own interval. With
// feedback.states_check = retire (the default) it retires the state-only
// memories GitHub contradicts, as an invalidation reversible with forget
// --restore, never a purge, and lists the plan-only ones GitHub settled:
// a plan is retired only by memory states --retire, which the user runs
// after reading the list (ruled on issue 368: each hand check found
// plans wrongly listed).
// With list it records them all.
// The same run checks the briefing pages' open items (briefing_check.go,
// decision 0096 §6). Never in a hook: the hooks make no GitHub call.

const (
	// statesCheckEvery: the check runs at most this often (a local
	// marker; the briefing's refresh floor), and at the first tick after
	// a briefing page refreshed.
	statesCheckEvery = 6 * time.Hour
	// statesRetireCap: the most retirements of one run (a starting
	// value); a run that finds more retires none, and doctor names
	// memory states --retire for the user to review them.
	statesRetireCap = 20
	// statesCheckActor names the check in the journal's forget lines.
	statesCheckActor = "states_check"
)

// statesCheckBudget bounds the step (its own 30 s per gh call within).
// The check of the state and plan memories stops briefingCheckShare
// before the step's end: the briefing pages' open items, checked after
// it, keep at least that much, however many memories there are.
var (
	statesCheckBudget  = 120 * time.Second
	briefingCheckShare = 40 * time.Second
)

// statesCheckInTick runs the check when due and says what it did, ""
// when it did not run or found nothing to say. The caller has checked
// the server answers and is the one joined. ledger is the tick's read of
// the feedback ledger (a restore journaled here stamps an unhide).
func statesCheckInTick(ctx context.Context, d paths.Dirs, cfg config.Config, cl *hindsight.Client, tw *telemetry.Writer, ledger *tickRead) string {
	mode := cfg.Feedback.StatesCheck
	if mode != "list" && mode != "retire" {
		return ""
	}
	last, had := state.LoadStatesCheck(d)
	at := now().UTC()
	rec := state.StatesCheck{At: at, Mode: mode, Status: "done"}
	if _, err := ghLookPath("gh"); err != nil {
		if !had || last.Status != "no_gh" || at.Sub(last.At) >= statesCheckEvery {
			rec.Status = "no_gh"
			_ = state.SaveStatesCheck(d, rec)
		}
		return ""
	}
	if had && last.Status != "no_gh" && !statesCheckDue(ctx, cl, cfg, last, at) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, statesCheckBudget)
	defer cancel()
	bank := cfg.Server.Bank
	facts, projects, owners, err := stateFactsOf(ctx, cl, bank, d, cfg, "")
	var res statesResult
	var pages briefingCheckTotals
	var pagesErr error
	if err == nil {
		// one run for both: each GitHub item asked once (decision 0096 §6),
		// the memories within their share, the pages in what is left
		deadline, _ := ctx.Deadline()
		memCtx, memCancel := context.WithDeadline(ctx, deadline.Add(-briefingCheckShare))
		c := newStatesChecker(memCtx, projects, owners)
		res, err = c.check(facts, restoreGuard(cl, bank, tickUnhidden(ledger)))
		memCancel()
		if err == nil {
			c.ctx = ctx
			if pages, pagesErr = checkBriefingPages(ctx, d, cfg, cl, c, at); errors.Is(pagesErr, errGHAuth) {
				err = pagesErr
			}
		}
	}
	switch {
	case errors.Is(err, errGHAuth):
		rec.Status = "gh_logged_out"
	case err != nil:
		rec.Status, rec.Error = "failed", err.Error()
	}
	if err != nil {
		_ = state.SaveStatesCheck(d, rec)
		tw.Emit(telemetry.Raw{Name: "states_check", Fields: map[string]any{"mode": mode, "status": rec.Status}})
		return ""
	}
	rec.Read, rec.Checked, rec.StillOpen, rec.Skipped = res.Read, res.Checked, res.StillOpen, res.Skipped
	if pagesErr != nil { // the memories' verdicts stand; the pages wait for the next run
		rec.BriefingError = pagesErr.Error()
	}
	rec.Outdated, rec.Review = statesFacts(res.Outdated), statesFacts(res.Review)
	// the tick retires state-only memories; a plan GitHub settled stays
	// listed (record, tick line, doctor) for the user to retire
	retirable := slices.DeleteFunc(slices.Clone(res.Outdated), func(f stateFact) bool { return f.Kind != stateKind })
	var retireErr error
	switch {
	case mode != "retire" || len(retirable) == 0:
	case len(retirable) > statesRetireCap:
		rec.Status, rec.OverCap = "over_cap", true
	default:
		// A restore made between the verdict above and this write is
		// retired once more: the window is the run's few seconds, and the
		// retirement is an invalidation forget --restore undoes.
		for _, f := range retirable {
			if retireErr = cl.Invalidate(ctx, bank, f.ID, retireReason(f, "backsight jobs tick"), false); retireErr != nil {
				break
			}
			rec.Retired = append(rec.Retired, f.ID)
		}
		if len(rec.Retired) > 0 && cfg.Feedback.Enabled {
			j := feedback.NewJournal(d.FeedbackDir(), feedback.Common{Binary: buildinfo.Version})
			kinds, ids := retiredByKind(res, rec.Retired)
			for _, k := range kinds {
				_ = j.AppendFolded(feedback.Event{Kind: "forget", IDs: ids[k], Source: statesCheckActor, Kinds: k})
			}
			ledger.again()
		}
		if retireErr != nil {
			rec.Status = "partial"
			rec.Error = "retired " + fmt.Sprint(len(rec.Retired)) + " of " + fmt.Sprint(len(retirable)) + ", then: " + retireErr.Error()
		}
	}
	_ = state.SaveStatesCheck(d, rec)
	fields := map[string]any{"mode": mode, "status": rec.Status, "read": rec.Read, "checked": rec.Checked, "outdated": len(rec.Outdated),
		"review": len(rec.Review), "still_open": rec.StillOpen, "retired": len(rec.Retired), "over_cap": rec.OverCap}
	for k, v := range rec.Skipped {
		fields["skipped_"+k] = v
	}
	if pagesErr != nil {
		fields["briefing_failed"] = true
	}
	if pages.Pages > 0 { // the briefing pages' open items: lines, checked, contradicted on every item
		fields["briefing_pages"], fields["open_items"], fields["open_items_checked"], fields["open_items_contradicted"] = pages.Pages, pages.Lines, pages.Checked, pages.Contradicted
	}
	tw.Emit(telemetry.Raw{Name: "states_check", Fields: fields})
	return statesTickText(rec)
}

// statesCheckDue: the last run is statesCheckEvery old, or a briefing
// page refreshed since (its open items may name what closed since).
func statesCheckDue(ctx context.Context, cl *hindsight.Client, cfg config.Config, last state.StatesCheck, at time.Time) bool {
	if at.Sub(last.At) >= statesCheckEvery || at.Before(last.At) {
		return true
	}
	if briefingFor(cfg) != "model" {
		return false
	}
	models, err := cl.MentalModelsMetadata(ctx, cfg.Server.Bank)
	if err != nil {
		return false
	}
	for _, m := range models {
		if !strings.HasPrefix(m.ID, briefingModelPrefix) {
			continue
		}
		if t, err := time.Parse(time.RFC3339Nano, m.LastRefreshedAt); err == nil && t.After(last.At) {
			return true
		}
	}
	return false
}

// tickUnhidden is restoreGuard's local answer from the tick's ledger.
func tickUnhidden(ledger *tickRead) func(string) bool {
	return func(id string) bool {
		l, err := ledger.read()
		return err == nil && !l.Memories[id].UnhiddenAt.IsZero()
	}
}

// statesFacts are facts as the record keeps them: ids and refs, no text.
func statesFacts(facts []stateFact) []state.StatesFact {
	out := make([]state.StatesFact, 0, len(facts))
	for _, f := range facts {
		sf := state.StatesFact{ID: f.ID, Project: f.Project, Kind: f.Kind, Items: []state.StatesItem{}}
		for _, r := range f.Refs {
			sf.Items = append(sf.Items, state.StatesItem{Ref: r.Ref, State: r.State, At: r.At, Release: r.Release})
		}
		out = append(out, sf)
	}
	return out
}

// statesTickText is the tick's line for the check, "" when it found
// nothing GitHub contradicts. In retire mode its counts are the state
// memories the tick retires, the plans it lists apart.
func statesTickText(rec state.StatesCheck) string {
	n, plans := len(rec.Outdated), 0
	what := fmt.Sprintf("%d %s GitHub contradicts", n, stateMemories(n))
	if rec.Mode == "retire" {
		plans = rec.ListedPlans()
		n -= plans
		what = fmt.Sprintf("%d %s GitHub contradicts", n, forms(n, "state memory", "state memories"))
	}
	var line string
	switch {
	case rec.OverCap:
		line = fmt.Sprintf("%s, more than the %d a run retires: none retired; review them with backsight memory states --retire", what, statesRetireCap)
	case rec.Status == "partial":
		line = fmt.Sprintf("retired %d of %s, the server refusing the rest (%s); the next run retries", len(rec.Retired), what, rec.Error)
	case len(rec.Retired) > 0:
		line = fmt.Sprintf("retired %s (undo one: backsight forget --restore <id>)", what)
	case n > 0:
		line = what + ", listed (backsight memory states)"
	}
	if plans > 0 {
		line = strings.TrimPrefix(line+fmt.Sprintf("; %d %s GitHub says %s done: listed, never retired automatically (read them, then backsight memory states --retire)",
			plans, forms(plans, "plan memory", "plan memories"), forms(plans, "is", "are")), "; ")
	}
	if r := len(rec.Review); r > 0 {
		line = strings.TrimPrefix(line+fmt.Sprintf("; %d more also %s a decision, convention or pitfall: listed for review (backsight memory states)", r, forms(r, "holds", "hold")), "; ")
	}
	return line
}
