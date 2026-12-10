package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/telemetry"
)

// staleHidden: a memory hidden on this machine is listed once it stayed
// hidden this long without the server rewriting it; before, it waits.
const staleHidden = feedback.StaleHidden

// staleMemory is one memory memory stale lists, with the command that
// moves it on.
type staleMemory struct {
	ID          string    `json:"id"`
	Shown       int       `json:"shown"`
	LastShown   time.Time `json:"last_shown,omitzero"`
	HiddenSince time.Time `json:"hidden_since,omitzero"`
	Wrong       int       `json:"wrong,omitempty"`
	// SessionProject and MemoryProject: a memory a session of another
	// project retired or hid, the two projects; empty otherwise.
	SessionProject string `json:"session_project,omitempty"`
	MemoryProject  string `json:"memory_project,omitempty"`
	Command        string `json:"command"`
}

type staleResult struct {
	NeverUsed []staleMemory `json:"never_used"`
	Hidden    []staleMemory `json:"hidden"`
	// Reported: the memories reported wrong or outdated, already retired;
	// always listed in --json (the agent contract), a count in the text
	// unless --reported (textReported).
	Reported      []staleMemory `json:"reported"`
	ReportedCount int           `json:"reported_count"`
	textReported  bool
}

// ids are the memories r's text lists, in the order it shows them.
func (r staleResult) ids() []string {
	var out []string
	for _, ms := range [][]staleMemory{r.NeverUsed, r.Hidden, r.textList()} {
		for _, m := range ms {
			out = append(out, m.ID)
		}
	}
	return out
}

// newMemoryStaleCmd is `memory stale`: what the ledger (with what was
// journaled since its last settle) says needs the user's review. This
// machine's ledger only: the other machines' counts and hidings, which
// recall weighs, are theirs to list. A listing: it reads local files and
// writes nothing, neither the ledger nor the journal. The memories
// reported wrong or outdated are already retired and only grow: they are
// a count unless --reported lists them.
func newMemoryStaleCmd(e *env) *cobra.Command {
	var listReported bool
	cmd := &cobra.Command{
		Use:   "stale",
		Short: "List the memories to review: shown often and never used, or hidden for 7 days, with the command for each, and count those reported wrong or outdated (already retired)",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _, err := loadServerConfig()
			if err != nil {
				return err
			}
			d, _, err := machine()
			if err != nil {
				return err
			}
			tw := telemetry.New(d.State, telemetry.Common{BinaryVersion: buildinfo.Version})
			l, err := commandLedger(d, cfg, tw).All()
			if err != nil {
				return blocked(err)
			}
			at := now()
			res := staleOf(l, cfg.Feedback.StaleShows, at)
			events, _, _ := feedback.Read(d.FeedbackDir(), time.Time{}) // what it could read
			markCrossProject(&res, events)
			res.textReported = listReported
			return e.emit("memory stale", res, func() string { return staleText(res, at) })
		},
	}
	cmd.Flags().BoolVar(&listReported, "reported", false, "also list in the text the memories reported wrong or outdated, already retired, each with the command that deletes it for good (--json always lists them)")
	return cmd
}

// staleOf is feedback.Stale's three lists (the one definition, shared with
// the dashboard's stale counts), each memory with its counts and the
// command that moves it on, and how many were reported.
func staleOf(l feedback.Ledger, shows int, at time.Time) staleResult {
	lists := feedback.Stale(l, shows, at)
	memory := func(id string) staleMemory {
		m := l.Memories[id]
		return staleMemory{ID: id, Shown: m.Shown, LastShown: m.LastShown, Wrong: m.Wrong, Command: "backsight forget " + id}
	}
	res := staleResult{NeverUsed: []staleMemory{}, Hidden: []staleMemory{}, Reported: []staleMemory{}}
	for _, id := range lists.NeverUsed {
		res.NeverUsed = append(res.NeverUsed, memory(id))
	}
	for _, id := range lists.Hidden {
		// Hidden because the server could not list its source facts: a
		// forget fails on it until it can, a restore always works.
		s := memory(id)
		s.HiddenSince, s.Command = l.Memories[id].Hidden.Since, "backsight forget --restore "+id
		res.Hidden = append(res.Hidden, s)
	}
	res.ReportedCount = len(lists.Reported)
	for _, id := range lists.Reported {
		// Already invalidated: a plain forget changes nothing on the
		// server. --purge lists what deleting it for good takes, and
		// deletes only with --yes.
		s := memory(id)
		s.Command += " --purge"
		res.Reported = append(res.Reported, s)
	}
	return res
}

// markCrossProject names the two projects of each hidden or reported
// memory that a session of another project retired or hid last.
func markCrossProject(r *staleResult, events []feedback.Event) {
	last := map[string]feedback.Event{}
	for _, e := range events {
		if e.Kind == feedback.KindRetire || e.Kind == feedback.KindHide {
			for _, id := range e.IDs {
				last[id] = e
			}
		}
	}
	for _, ms := range [][]staleMemory{r.Hidden, r.Reported} {
		for i := range ms {
			if e, ok := last[ms[i].ID]; ok && e.CrossProject() {
				ms[i].SessionProject, ms[i].MemoryProject = e.Project, e.MemoryProject
			}
		}
	}
}

// textList is the reported memories the text lists: all with --reported,
// none otherwise (a count line stands for them).
func (r staleResult) textList() []staleMemory {
	if r.textReported {
		return r.Reported
	}
	return nil
}

func staleText(r staleResult, at time.Time) string {
	if len(r.ids()) == 0 && r.ReportedCount == 0 {
		return "Nothing needs review: no memory shown often and never used, hidden for 7 days, or reported wrong or outdated.\n"
	}
	var b strings.Builder
	if len(r.ids()) == 0 {
		b.WriteString("Nothing needs review: no memory shown often and never used, or hidden for 7 days.\n")
	}
	cross := false
	for _, sec := range []struct {
		title, footer string
		ms            []staleMemory
	}{
		{"Shown often, never used", "", r.NeverUsed},
		{"Hidden, not rewritten for 7 days", "Hidden on this machine, so recall here skips them, until the server rewrites them; `backsight forget <id>` retires one for good once the server lists its source facts.", r.Hidden},
		{"Reported wrong or outdated", "", r.textList()},
	} {
		if len(sec.ms) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(sec.title + "\n")
		for _, m := range sec.ms {
			age := "-"
			if !m.LastShown.IsZero() {
				age = recall.Age(at.Sub(m.LastShown)) + " ago"
			}
			projects := ""
			if m.MemoryProject != "" {
				projects, cross = safeProject(m.SessionProject)+" → "+safeProject(m.MemoryProject)+"  ", true
			}
			fmt.Fprintf(&b, "%s  shown %d  %s  %s%s\n", shortID(m.ID), m.Shown, age, projects, m.Command)
		}
		if sec.footer != "" {
			b.WriteString(sec.footer + "\n")
		}
	}
	if !r.textReported && r.ReportedCount > 0 {
		// The retired only grow (a retirement stays until a restore): a
		// count, so they never bury the few that need a look.
		them := "them"
		if r.ReportedCount == 1 {
			them = "it"
		}
		if len(r.ids()) > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d reported wrong or outdated, already retired: `backsight memory stale --reported` lists %s.\n", r.ReportedCount, them)
	}
	if cross {
		b.WriteString("\n<session's project> → <memory's project>: a session of one project retired a memory of the other.")
	}
	b.WriteString("\nbacksight forget --restore <id> undoes a retirement")
	if len(r.textList()) > 0 {
		b.WriteString("; --purge alone only lists what deleting for good would remove, and adding --yes deletes it")
	}
	b.WriteString(".\n")
	return b.String()
}
