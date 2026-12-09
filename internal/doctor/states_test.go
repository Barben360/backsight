package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/state"
)

// The states check: what the tick's last check of the state memories
// against GitHub found, a warning when a run found more than it may
// retire (the user reviews them) or the server refused part of its
// retirements, information when gh is missing or logged out, or the
// check lists only.
func TestCheckStatesCheck(t *testing.T) {
	at := usageNow.Add(-time.Hour)
	with := func(rec *state.StatesCheck) paths.Dirs {
		d := paths.Dirs{State: t.TempDir()}
		if rec != nil {
			if err := state.SaveStatesCheck(d, *rec); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	facts := func(n int) []state.StatesFact {
		out := make([]state.StatesFact, n)
		for i := range out {
			out[i] = state.StatesFact{ID: "m", Items: []state.StatesItem{{Ref: "acme/tool#1", State: "merged"}}}
		}
		return out
	}
	plan := func(id string) state.StatesFact {
		return state.StatesFact{ID: id, Kind: "plan", Items: []state.StatesItem{{Ref: "acme/tool#2", State: "merged"}}}
	}
	for _, tc := range []struct {
		name   string
		mode   string
		rec    *state.StatesCheck
		status Status
		words  []string
	}{
		{"off", "off", nil, Info, []string{`states_check = "off"`}},
		{"not run yet", "list", nil, OK, []string{"not run yet"}},
		{"no gh", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "no_gh"}, Info, []string{"gh CLI is not installed", "https://cli.github.com"}},
		{"logged out", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "gh_logged_out"}, Info, []string{"not logged in", "gh auth login"}},
		{"over the cap", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "over_cap", OverCap: true, Outdated: facts(21)}, Warn,
			[]string{"21 state memories", "none retired", "backsight memory states --retire"}},
		{"retired", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "done", Outdated: facts(2), Retired: []string{"a", "b"}}, OK, []string{"retired 2 state memories"}},
		// retire mode retires state memories only: a plan GitHub settled is listed for the user
		{"retired, plans listed", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "done", Outdated: append(facts(2), plan("p1"), plan("p2")), Retired: []string{"a", "b"}}, Info,
			[]string{"retired 2 state memories", "2 plan memories GitHub says are done", "never retired automatically", "backsight memory states --retire"}},
		{"plans listed only", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "done", Outdated: []state.StatesFact{plan("p1")}}, Info,
			[]string{"1 plan memory GitHub says is done", "never retired automatically", "backsight memory states"}},
		{"over the cap with plans", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "over_cap", OverCap: true, Outdated: append(facts(21), plan("p1"))}, Warn,
			[]string{"21 state memories", "1 plan memory GitHub says is done"}},
		{"partial", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "partial", Outdated: facts(3), Retired: []string{"a"}, Error: "retired 1 of 3, then: HTTP 503"}, Warn,
			[]string{"retired 1 of 3", "HTTP 503", "jobs tick retries", "backsight memory states --retire"}},
		{"retire record, none retired", "retire", &state.StatesCheck{At: at, Mode: "retire", Status: "done", Outdated: facts(2)}, Info,
			[]string{"2 state memories GitHub contradicts, not retired by that run", "backsight memory states --retire"}},
		{"listed", "list", &state.StatesCheck{At: at, Mode: "list", Status: "done", Outdated: facts(3)}, Info, []string{"3 state and plan memories", "not retired", "backsight memory states"}},
		{"to review", "list", &state.StatesCheck{At: at, Mode: "list", Status: "done", Review: facts(1)}, Info, []string{"1 memory", "backsight memory states"}},
		{"nothing", "list", &state.StatesCheck{At: at, Mode: "list", Status: "done", Read: 40, Checked: 3, StillOpen: 3}, OK, []string{"40 state and plan memories read", "none contradicted"}},
		{"one memory", "list", &state.StatesCheck{At: at, Mode: "list", Status: "done", Read: 1, Checked: 1, StillOpen: 1}, OK, []string{"1 state or plan memory read"}},
		{"pages not checked", "list", &state.StatesCheck{At: at, Mode: "list", Status: "done", Read: 40, Checked: 3, StillOpen: 3, BriefingError: "listing the briefing pages: HTTP 500"}, Info,
			[]string{"40 state and plan memories read", "briefing pages' open items were not checked", "HTTP 500", "not yet checked until the next check"}},
	} {
		c := checkStatesCheck(with(tc.rec), tc.mode)
		text := c.Summary + " | " + c.Detail + " | " + c.Fix
		if c.ID != "states-check" || c.Status != tc.status {
			t.Errorf("%s: %+v, want %s", tc.name, c, tc.status)
		}
		for _, w := range tc.words {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q lacks %q", tc.name, text, w)
			}
		}
	}
}
