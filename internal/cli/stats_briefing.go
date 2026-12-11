package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/stats"
)

// briefingDays is `stats briefing`'s default window, the length of an
// A/B's run (decision 0100 §4).
const briefingDays = 28

// newStatsBriefingCmd is `stats briefing` (decision 0100 §5): what the
// sessions of the window did with their briefing, per A/B arm, and the
// comparison of the rule fixed before the data. Read only, from the
// local telemetry.
func newStatsBriefingCmd(e *env, f *viewFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "briefing",
		Short: "Compare the two briefings: what the sessions did with theirs, per arm of recall.briefing_ab (default the last 28 days)",
		Args:  usageArgs(cobra.NoArgs),
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return refuseViewFlags(cmd, append([]string{"client"}, viewFlagNames...)...)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			from, to, err := briefingWindow(cmd, *f)
			if err != nil {
				return err
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			cfg, err := config.Load(d.ConfigFile(), d, home) // no config: the defaults
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return blocked(err)
			}
			rows, err := stats.LoadBriefingOutcomes(d.TelemetryDir(), from, to)
			if err != nil {
				return blocked(err)
			}
			r := stats.Briefings(rows, from, to)
			r.BriefingAB, r.Feedback = cfg.Recall.BriefingAB, cfg.Feedback.Enabled
			return e.emit("stats briefing", r, func() string { return briefingText(r, cfg.Recall.Briefing) })
		},
	}
}

// briefingWindow is the window --days or --since/--until give, the last
// briefingDays days without them.
func briefingWindow(cmd *cobra.Command, f viewFlags) (from, to time.Time, err error) {
	days := briefingDays
	if cmd.Flags().Changed("days") {
		if f.since != "" || f.until != "" {
			return from, to, &output.Error{Code: output.Usage, Message: "give either --days or --since/--until"}
		}
		if f.days < 1 || f.days > 365 {
			return from, to, &output.Error{Code: output.Usage, Message: "days: a whole number from 1 to 365"}
		}
		days = f.days
	}
	to = now()
	if f.until != "" {
		if f.since == "" {
			return from, to, &output.Error{Code: output.Usage, Message: "--until needs --since"}
		}
		if to, err = parseWhen(f.until); err != nil {
			return from, to, &output.Error{Code: output.Usage, Message: "--until: " + err.Error()}
		}
	}
	from = to.Add(-time.Duration(days) * 24 * time.Hour)
	if f.since != "" {
		if from, err = parseWhen(f.since); err != nil {
			return from, to, &output.Error{Code: output.Usage, Message: "--since: " + err.Error()}
		}
		if !from.Before(to) || to.Sub(from) > 366*24*time.Hour {
			return from, to, &output.Error{Code: output.Usage, Message: "--since must be before --until (or now), at most 366 days before"}
		}
	}
	return from, to, nil
}

// armNames are the arms' column headings.
var armNames = map[string]string{stats.ArmModel: "page (model)", stats.ArmRecent: "list (recent)", stats.ArmOutside: "outside the A/B"}

// briefingText is `stats briefing` as text: one column per arm, then what
// recall.briefing (setting) and the A/B's settings make of it, and the
// comparison or what it still needs.
func briefingText(r stats.BriefingReport, setting string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Briefings of the sessions over from %s → %s (UTC)\n\n", r.From.UTC().Format("2006-01-02 15:04"), r.To.UTC().Format("2006-01-02 15:04"))
	row := func(label string, cell func(a stats.BriefingArm) string) {
		line := fmt.Sprintf("%-26s", label)
		for _, a := range r.Arms {
			line += fmt.Sprintf("%-20s", cell(a))
		}
		b.WriteString(strings.TrimRight(line, " ") + "\n")
	}
	row("", func(a stats.BriefingArm) string { return armNames[a.Arm] })
	row("Sessions", func(a stats.BriefingArm) string { return fmt.Sprint(a.Sessions) })
	row("Left out, no prompt", func(a stats.BriefingArm) string { return fmt.Sprint(a.NoPrompt) })
	row("Briefing used", func(a stats.BriefingArm) string {
		return fmt.Sprintf("%d of %d (%s)", a.Used, a.Sessions, pct(a.Used, a.Sessions))
	})
	row("Nothing to show", func(a stats.BriefingArm) string { return fmt.Sprint(a.Empty) })
	row("Given a page", func(a stats.BriefingArm) string {
		if a.Arm == stats.ArmRecent {
			return "-"
		}
		return fmt.Sprintf("%d of %d", a.Pages, a.Sessions)
	})
	row("Page credited", func(a stats.BriefingArm) string {
		if a.Pages == 0 {
			return "-"
		}
		return fmt.Sprintf("%d of %d", a.PagesCredited, a.Pages)
	})
	row("Listed memories used", func(a stats.BriefingArm) string { return fmt.Sprintf("%d of %d", a.ItemsUsed, a.Items) })
	row("Memories used per turn", func(a stats.BriefingArm) string {
		if a.Turns == 0 {
			return "-"
		}
		return fmt.Sprintf("%.2f (%d turns)", a.UsedPerTurn, a.Turns)
	})
	row("First turn searched", func(a stats.BriefingArm) string { return pct(a.FirstSearched, a.Sessions) })
	row("In force (pages)", func(a stats.BriefingArm) string {
		var parts []string
		for _, k := range stats.InForceKeys(a.InForce) {
			parts = append(parts, fmt.Sprintf("%s %d", k, a.InForce[k]))
		}
		if len(parts) == 0 {
			return "-"
		}
		return strings.Join(parts, ", ")
	})
	b.WriteString("\n")
	switch {
	case !r.Feedback && r.BriefingAB:
		b.WriteString("Recording    nothing is recorded while feedback.enabled = false, though recall.briefing_ab is on: set feedback.enabled = true, or recall.briefing_ab = false\n")
	case !r.Feedback:
		b.WriteString("Recording    nothing is recorded while feedback.enabled = false\n")
	}
	if r.BriefingAB && setting == "recent" {
		b.WriteString("Cost         recall.briefing is \"recent\", but recall.briefing_ab creates the pages it compares and the server's LLM rewrites them for as long as it is on\n")
	}
	b.WriteString(comparisonText(r))
	return b.String()
}

// wholeRun is the flag that reads a run longer than the default window.
const wholeRun = "--since <the day you turned recall.briefing_ab on>"

// comparisonText is the comparison the rule reads, or why there is none
// yet, then the rule.
func comparisonText(r stats.BriefingReport) string {
	m, rc := r.Arms[0], r.Arms[1]
	if m.Sessions+rc.Sessions == 0 && !r.BriefingAB {
		return "Comparison   none: every session gets the same briefing (turn on recall.briefing_ab)\n"
	}
	line := ""
	switch c, need := r.Comparison, r.TooEarly; {
	case c != nil:
		verdict := "the page is not ahead by that"
		if c.ModelAhead {
			verdict = "the page is ahead by at least that"
		}
		line = fmt.Sprintf("briefing used, page less list: %+.1f points; these counts detect %.1f points or more: %s", 100*c.Difference, 100*c.Detectable, verdict)
	case need != nil:
		used := m.Used + rc.Used
		var more []string
		for _, n := range []struct {
			n    int
			what string
		}{{need.ModelSessions, "with the page"}, {need.RecentSessions, "with the list"}, {need.Used, "that used it"}, {need.Unused, "that did not"}} {
			if n.n > 0 {
				more = append(more, fmt.Sprintf("%d more %s", n.n, n.what))
			}
		}
		line = fmt.Sprintf("too early to tell: %s with the page, %d with the list; %d used their briefing, %d did not. Still needed: %s. Only the last %d days are read by default: %s reads the whole run",
			plural(m.Sessions, "session"), rc.Sessions, used, m.Sessions+rc.Sessions-used, strings.Join(more, ", "), briefingDays, wholeRun)
	}
	return "Comparison   " + line + "\n" +
		"Rule         read once, at the end of the run (28 days, or later if it is still too early then), never before, with " + wholeRun + ": the page stays the default only when it is ahead by at least what the counts detect; otherwise the list by date becomes it\n"
}
