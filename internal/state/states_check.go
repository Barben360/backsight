package state

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/paths"
)

// StatesCheck is the record of jobs tick's last check of the
// delivered-state memories against GitHub (<state>/states-check.json,
// decision 0096 §4): what it found and did, for doctor, and the items
// GitHub contradicted (Contradicted), for the briefing's open items.
// Ids, refs, numbers and enums only, never a memory's text.
type StatesCheck struct {
	At     time.Time `json:"at"`
	Mode   string    `json:"mode"`   // list | retire (feedback.states_check)
	Status string    `json:"status"` // done | partial | over_cap | no_gh | gh_logged_out | failed
	Error  string    `json:"error,omitempty"`
	// Read: live state and plan memories read; Checked: of those, a state
	// saying an item is still open, unreleased or not pushed, or a plan
	// naming an item; StillOpen: GitHub agrees.
	Read      int `json:"read"`
	Checked   int `json:"checked"`
	StillOpen int `json:"still_open"`
	// Outdated: the state-only or plan-only memories GitHub contradicts
	// (in retire mode the state-only ones retired under the cap, the plans
	// listed only); Review: contradicted too but holding another kind,
	// never retired by the check.
	Outdated []StatesFact `json:"outdated"`
	Review   []StatesFact `json:"review"`
	// Retired: the ids this run retired; OverCap: it found more than a run
	// may retire, and retired none.
	Retired []string       `json:"retired,omitempty"`
	OverCap bool           `json:"over_cap,omitempty"`
	Skipped map[string]int `json:"skipped,omitempty"`
	// BriefingError: the briefing pages' open items could not be checked
	// this run (their listing failed); the memories' verdicts above stand.
	BriefingError string `json:"briefing_error,omitempty"`
}

// StatesFact is a memory GitHub contradicts and the items it names.
type StatesFact struct {
	ID      string `json:"id"`
	Project string `json:"project,omitempty"`
	// Kind: state, or plan for a plan naming an item (decision 0096 §8);
	// empty in records written before.
	Kind  string       `json:"kind,omitempty"`
	Items []StatesItem `json:"items"`
}

// StatesItem is an item as GitHub has it: Ref owner/repo#n (or
// owner/repo@tag for a release), State merged, closed, released or
// published, At when (a release's publication for released), Release the
// release holding a pull request said unreleased.
type StatesItem struct {
	Ref     string    `json:"ref"`
	State   string    `json:"state"`
	At      time.Time `json:"at,omitzero"`
	Release string    `json:"release,omitempty"`
}

// Contradicted lists every item the check found done, each once, in the
// order found: the pull requests, issues and releases a line naming them
// as still open or unreleased is contradicted by, with their closing time.
func (c StatesCheck) Contradicted() []StatesItem {
	var out []StatesItem
	for _, f := range slices.Concat(c.Outdated, c.Review) {
		for _, it := range f.Items {
			if !slices.ContainsFunc(out, func(o StatesItem) bool { return o.Ref == it.Ref }) {
				out = append(out, it)
			}
		}
	}
	return out
}

// ListedPlans counts the plan memories GitHub settled that the run listed
// without retiring: jobs tick retires state memories only, and a plan
// waits for the user's memory states --retire.
func (c StatesCheck) ListedPlans() int {
	n := 0
	for _, f := range c.Outdated {
		if f.Kind == "plan" && !slices.Contains(c.Retired, f.ID) {
			n++
		}
	}
	return n
}

// StatesCheckFile is where the record lives.
func StatesCheckFile(d paths.Dirs) string { return filepath.Join(d.State, "states-check.json") }

// LoadStatesCheck reads the record; ok false when there is none or it
// does not parse.
func LoadStatesCheck(d paths.Dirs) (StatesCheck, bool) {
	var c StatesCheck
	raw, err := fsutil.ReadFileShared(StatesCheckFile(d))
	if err != nil || json.Unmarshal(raw, &c) != nil {
		return StatesCheck{}, false
	}
	return c, true
}

// SaveStatesCheck writes the record atomically.
func SaveStatesCheck(d paths.Dirs, c StatesCheck) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(StatesCheckFile(d), append(raw, '\n'), 0o600)
}
