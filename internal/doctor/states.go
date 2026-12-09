package doctor

import (
	"fmt"
	"strings"

	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
)

// statesRetireCap is the most memories one run of the states check
// retires (the tick's statesRetireCap).
const statesRetireCap = 20

// checkStatesCheck reports jobs tick's last check of the state memories
// against GitHub (decision 0096 §4), from its record: a warning when a
// run found more than it may retire, so retired none and leaves the
// review to the user, or when the server refused part of its
// retirements; information when gh is missing or logged out (the
// check is skipped, as it should be on a machine without gh), or when the
// check lists only. mode is feedback.states_check.
func checkStatesCheck(d paths.Dirs, mode string) Check {
	c := Check{ID: "states-check", Status: OK}
	if mode == "off" {
		c.Status, c.Summary = Info, `off ([feedback] states_check = "off"): the state and plan memories are not checked against GitHub`
		return c
	}
	rec, ok := state.LoadStatesCheck(d)
	if !ok {
		c.Summary = "not run yet: jobs tick checks the state and plan memories against GitHub every 6 hours"
		return c
	}
	when := rec.At.Local().Format("2006-01-02 15:04")
	n, review := len(rec.Outdated), len(rec.Review)
	noun := stateMemories
	plans := 0 // retire mode: the plans GitHub settled, listed, never retired by the tick
	if rec.Mode == "retire" {
		plans = rec.ListedPlans()
		n -= plans
		noun = func(k int) string { return forms(k, "state memory", "state memories") }
	}
	memories := func(k int) string {
		if k == 1 {
			return "1 memory"
		}
		return fmt.Sprintf("%d memories", k)
	}
	switch rec.Status {
	case "no_gh":
		c.Status, c.Summary = Info, "skipped: the gh CLI is not installed, so the state and plan memories are not checked against GitHub"
		c.Fix = "install gh (https://cli.github.com) and run gh auth login, if you want them checked"
		return c
	case "gh_logged_out":
		c.Status, c.Summary = Info, "skipped at "+when+": gh is not logged in to GitHub"
		c.Fix = "gh auth login, if you want the state and plan memories checked against GitHub"
		return c
	case "failed":
		c.Status, c.Summary = Info, "the last check ("+when+") failed: "+rec.Error
		return c
	case "over_cap":
		c.Status = Warn
		c.Summary = fmt.Sprintf("%d %s GitHub contradicts at %s, more than the %d a run retires: none retired", n, noun(n), when, statesRetireCap)
		c.Fix = "backsight memory states --retire (read the list first: backsight memory states)"
	case "partial":
		c.Status = Warn
		c.Summary = fmt.Sprintf("the last check (%s) retired %d of %d %s GitHub contradicts, then failed: %s", when, len(rec.Retired), n, noun(n), rec.Error)
		c.Fix = "jobs tick retries at its next run; to retire them now: backsight memory states --retire"
	case "done":
		switch {
		case len(rec.Retired) > 0:
			c.Summary = fmt.Sprintf("last check %s: retired %d %s GitHub contradicts (undo one: backsight forget --restore <id>)", when, len(rec.Retired), noun(len(rec.Retired)))
		case n > 0 && rec.Mode == "retire":
			// not written today: a done retire run retired every state
			// memory it listed; kept so an odd record still reads true
			c.Status = Info
			c.Summary = fmt.Sprintf("last check %s: %d %s GitHub contradicts, not retired by that run", when, n, noun(n))
			c.Fix = "backsight memory states --retire (read the list first: backsight memory states)"
		case n > 0:
			c.Status = Info
			c.Summary = fmt.Sprintf("last check %s: %d %s GitHub contradicts, listed and not retired (states_check = %q)", when, n, stateMemories(n), rec.Mode)
			c.Fix = "backsight memory states"
		case review == 0 && plans == 0:
			c.Summary = fmt.Sprintf("last check %s: %d %s read, %d saying an item is still open or unreleased, none contradicted", when, rec.Read, stateMemories(rec.Read), rec.Checked)
		}
	}
	if plans > 0 {
		text := fmt.Sprintf("%d plan %s GitHub says %s done: listed, never retired automatically; read them, then retire them with backsight memory states --retire",
			plans, forms(plans, "memory", "memories"), forms(plans, "is", "are"))
		if c.Summary == "" {
			c.Summary = "last check " + when + ": " + text
		} else {
			c.Detail = text
		}
		if c.Status == OK {
			c.Status = Info
		}
		if c.Fix == "" {
			c.Fix = "backsight memory states"
		}
	}
	if review > 0 {
		if c.Summary == "" {
			c.Status, c.Summary = Info, "last check "+when
		}
		c.Detail = strings.TrimPrefix(c.Detail+"; "+fmt.Sprintf("%s GitHub contradicts also %s a decision, convention or pitfall: never retired by the check, review with backsight memory states", memories(review), forms(review, "holds", "hold")), "; ")
		if c.Fix == "" {
			c.Fix = "backsight memory states"
		}
	}
	if rec.BriefingError != "" {
		if c.Summary == "" {
			c.Summary = "last check " + when
		}
		if c.Status == OK {
			c.Status = Info
		}
		c.Detail = strings.TrimPrefix(c.Detail+"; the briefing pages' open items were not checked ("+rec.BriefingError+"): they read as not yet checked until the next check", "; ")
	}
	return c
}

// stateMemories counts the memories the check reads: states and plans.
func stateMemories(n int) string { return forms(n, "state or plan memory", "state and plan memories") }

// forms is one when n is 1, else many.
func forms(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
