package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/setup"
)

type reattributeFlags struct {
	plan              bool
	allowSubscription bool
	allowPreview      bool
	answers           []string
}

func (f reattributeFlags) resume() string {
	cmd := "backsight retain reattribute"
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

// reattributeOptions are jobs maintain's: it backs up first itself, and
// never sends anything again (that costs extraction).
type reattributeOptions struct {
	backedUp bool // a backup was just taken: none here
	freeOnly bool // re-tags only, the re-sends left pending
}

type reattributeResult struct {
	Bank string `json:"bank"`
	// Action: planned | nothing | done | resends_pending
	Action   string                   `json:"action"`
	Plan     retain.ReattributionPlan `json:"plan"`
	Backup   string                   `json:"backup,omitempty"`   // the verified archive taken first
	Retagged []string                 `json:"retagged"`           // documents moved in place
	Deferred int                      `json:"deferred,omitempty"` // moves left to a later run (MaxRetags)
	Waiting  []string                 `json:"waiting,omitempty"`  // re-sends that waited for the server's queue: nothing changed for them
	Queued   []string                 `json:"queued"`             // sessions to be sent again by the next flush
	Failed   []string                 `json:"failed,omitempty"`   // "<document or session>: <why>"
	Note     string                   `json:"note,omitempty"`
}

func newRetainReattributeCmd(e *env) *cobra.Command {
	var f reattributeFlags
	cmd := &cobra.Command{
		Use:   "reattribute",
		Short: "File the memory already sent under the projects today's rules give",
		Long: `Judges every document sent from this machine against today's project rules.
A document whose whole content belongs to another project is re-tagged in
place, with no extraction; the server then consolidates the moved memories
again (a few LLM calls each), at most ` + strconv.Itoa(maxRetags) + ` documents per run. A session whose documents mix projects is sent again per
project, which costs extraction: it waits for --answer resend=yes.
A verified backup comes first. Running it again does nothing more.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := runReattribute(cmd.Context(), f, reattributeOptions{})
			return e.report("retain reattribute", res, func() string { return reattributeText(res) }, err)
		},
	}
	cmd.Flags().BoolVar(&f.plan, "plan", false, "list what would move and what a re-send would cost, change nothing")
	cmd.Flags().StringArrayVar(&f.answers, "answer", nil, "answer a question: resend=yes|no, backup=done (a remote server, backed up on its host)")
	cmd.Flags().BoolVar(&f.allowSubscription, "allow-subscription", false, "with the claude-code provider, let the server's work after the moves use your Claude subscription")
	cmd.Flags().BoolVar(&f.allowPreview, "allow-preview", false, "with a Mistral Public Preview model, let the moves and re-sends run on the current acknowledged scope")
	return cmd
}

// runReattribute is retain reattribute: plan, then (with writes to make) a
// verified backup, the maintenance lock, the plan again under it, the free
// re-tags, and the re-sends once answered. A run that got that far records
// what it left to send again, for doctor.
func runReattribute(ctx context.Context, f reattributeFlags, opt reattributeOptions) (reattributeResult, error) {
	res, err := reattribute(ctx, f, opt)
	if fe := (*foldsRecordError)(nil); errors.As(err, &fe) && !f.plan {
		if d, _, derr := machine(); derr == nil { // for doctor
			st, _, _ := retain.LoadReattributionStatus(d.State)
			st.Skipped, st.SkippedAt = fe.Error(), now().UTC()
			_ = retain.SaveReattributionStatus(d.State, st)
		}
		return res, err
	}
	if res.Action == "planned" || res.Action == "" {
		return res, err
	}
	st := retain.ReattributionStatus{JudgedAt: now().UTC(), Retagged: len(res.Retagged), Pending: []retain.Resend{}} // judged: no skip reason
	for _, r := range res.Plan.Resends {
		if !slices.Contains(res.Queued, r.Session) {
			st.Pending = append(st.Pending, r)
			st.Cost = st.Cost.Add(r.Estimate)
		}
	}
	answers, _ := parseAnswers(f.answers, "")
	d, _, derr := machine()
	switch answers["resend"] {
	case "no":
		st.Declined = true
	case "":
		// no answer this time (the daily job): a "no" given before stands
		// while the same sessions are left
		if derr == nil {
			if prev, ok, _ := retain.LoadReattributionStatus(d.State); ok && prev.Declined && retain.SamePending(prev.Pending, st.Pending) {
				st.Declined = true
			}
		}
	}
	if derr == nil {
		if serr := retain.SaveReattributionStatus(d.State, st); serr != nil && err == nil {
			err = &output.Error{Code: output.Partial, Resume: f.resume(), Message: "done, but what is left was not recorded for doctor: " + serr.Error()}
		}
	}
	return res, err
}

func reattribute(ctx context.Context, f reattributeFlags, opt reattributeOptions) (reattributeResult, error) {
	res := reattributeResult{Action: "planned", Retagged: []string{}, Queued: []string{}}
	answers, err := parseAnswers(f.answers, "")
	if err != nil {
		return res, err
	}
	for k, v := range answers {
		switch {
		case k == "resend" && (v == "yes" || v == "no"), k == "backup" && v == "done":
		case k == "resend" || k == "backup":
			return res, &output.Error{Code: output.Usage, Message: fmt.Sprintf("%s=%s: resend takes yes or no, backup takes done", k, v)}
		default:
			return res, &output.Error{Code: output.Usage, Message: "unknown answer " + k + ": retain reattribute asks resend and backup"}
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
	var previewScope *consentpkg.Record
	if !f.plan && !opt.freeOnly {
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
	// Never on a half-restored or half-updated server, nor before the
	// restore epoch is reconciled (as a flush).
	if f.plan {
		if err := fl.ReattributionGuard(ctx); err != nil {
			return res, &output.Error{Code: output.Blocked, Message: "not judged now: " + err.Error()}
		}
	} else {
		reconcile(ctx, fl)
		if err := fl.ReattributionGuard(ctx); err != nil {
			return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
		}
	}
	prices := retain.PricesForLLM(cfg.LLM)
	plan := func() (retain.ReattributionPlan, map[string][]string, error) {
		if err := readFolds(ctx, fl, d, cfg); err != nil {
			return retain.ReattributionPlan{}, nil, err
		}
		docs, err := fl.Client.ListDocuments(ctx, cfg.Server.Bank)
		if err != nil {
			return retain.ReattributionPlan{}, nil, blocked(err)
		}
		tags := map[string][]string{}
		for _, doc := range docs {
			tags[doc.ID] = doc.Tags
		}
		return fl.PlanReattribution(docs, allConversations(home), prices), tags, nil
	}
	p, _, err := plan()
	res.Plan = p
	if err != nil || f.plan {
		return res, err
	}
	resend := answers["resend"] == "yes" && !opt.freeOnly
	if len(p.Retags) == 0 && (!resend || len(p.Resends) == 0) {
		fl.KeepDecisions(p)
		return finishReattribute(res, f, opt, answers)
	}
	// The moves make the server consolidate again: on a subscription that
	// is the user's to allow, as for a backfill.
	if cfg.LLM.Provider == "claude-code" && !f.allowSubscription {
		return res, &output.Error{Code: output.NeedsUser, Resume: f.resume() + " --allow-subscription",
			Message: "the moves make the server consolidate the moved memories again, which the claude-code provider runs on your Claude subscription: add --allow-subscription to go on; nothing was changed"}
	}
	answered := map[string]bool{} // the sessions the cost was shown for
	for _, r := range p.Resends {
		answered[r.Session] = true
	}
	if !opt.backedUp {
		if res.Backup, err = verifiedBackup(ctx, d, cfg, "retain reattribute", f.resume(), answers["backup"] == "done"); err != nil {
			return res, err
		}
	}
	l, note, err := acquireMaintenance(d, "retain reattribute")
	if err != nil {
		return res, err
	}
	defer func() { _ = l.Release() }()
	res.Note = note
	// Under the lock: no flush runs, and nothing is queued on the server,
	// so the plan applied is the server's now.
	if err := fl.ReattributionGuard(ctx); err != nil {
		return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	p, tags, err := plan()
	res.Plan = p
	if err != nil {
		return res, err
	}
	// Re-sends first: a re-tag makes the server consolidate (operations
	// queued), and a re-send waits for an empty queue.
	if resend {
		for _, r := range p.Resends {
			if !answered[r.Session] {
				continue // planned after the answer: its cost was not shown
			}
			err := fl.ApplyResend(ctx, r)
			switch {
			case errors.Is(err, retain.ErrQueued):
				res.Waiting = append(res.Waiting, r.Session)
			case err != nil:
				res.Failed = append(res.Failed, r.Session+": "+err.Error())
			default:
				res.Queued = append(res.Queued, r.Session)
			}
		}
	}
	for i, r := range p.Retags {
		if i == maxRetags {
			res.Deferred = len(p.Retags) - maxRetags
			break
		}
		if err := fl.ApplyRetag(ctx, r, tags[r.Document]); err != nil {
			res.Failed = append(res.Failed, r.Document+": "+err.Error())
			continue
		}
		res.Retagged = append(res.Retagged, r.Document)
	}
	fl.KeepDecisions(p)
	return finishReattribute(res, f, opt, answers)
}

// maxRetags caps the moves of one run: each makes the server consolidate
// the moved memories again; the rest waits for the next run.
const maxRetags = 50

// finishReattribute gives the run's outcome its exit code: 40 when a write
// failed (the same command finishes it), 10 when re-sends wait for an
// answer, else 0.
func finishReattribute(res reattributeResult, f reattributeFlags, opt reattributeOptions, answers map[string]string) (reattributeResult, error) {
	pending := len(res.Plan.Resends) > len(res.Queued)
	switch {
	case len(res.Waiting) > 0 && len(res.Failed) == 0:
		res.Action = "resends_waiting"
		return res, &output.Error{Code: output.Blocked, Resume: f.resume(),
			Message: fmt.Sprintf("%d re-send(s) wait for the server's queue to empty, nothing was changed for them: run the same command again later", len(res.Waiting))}
	case len(res.Failed) > 0:
		res.Action = "partial"
		return res, &output.Error{Code: output.Partial, Resume: f.resume(),
			Message: fmt.Sprintf("%d write(s) failed (%s): run the same command again to finish", len(res.Failed), strings.Join(res.Failed, "; "))}
	case pending && answers["resend"] == "" && !opt.freeOnly:
		res.Action = "resends_pending"
		c := res.Plan.Cost
		return res, &output.Error{Code: output.NeedsUser, Resume: f.resume() + " --answer resend=yes",
			Questions: []setup.Question{{ID: "resend", Required: true, Options: []setup.Option{
				{Value: "yes", Label: "send them again per project", Cost: estimateText(c)},
				{Value: "no", Label: "leave them as they are"}},
				Prompt: fmt.Sprintf("%d session(s) hold documents that mix projects: send them again per project? Their documents are deleted first; %d record(s) now kept out of memory (an excluded path, a pause) are not sent again and so leave the memory for good", len(res.Plan.Resends), keptOut(res.Plan))}},
			Message: fmt.Sprintf("%d session(s) wait for --answer resend=yes (%s); the moves in place are done", len(res.Plan.Resends), estimateText(c))}
	case pending:
		res.Action = "resends_pending"
	case len(res.Retagged)+len(res.Queued) == 0:
		res.Action = "nothing"
	default:
		res.Action = "done"
	}
	return res, nil
}

// keptOut counts the records a plan's re-sends leave out.
func keptOut(p retain.ReattributionPlan) int {
	n := 0
	for _, r := range p.Resends {
		n += r.KeptOut
	}
	return n
}

// estimateText: an estimate's tokens and, when prices are known, cost.
func estimateText(e retain.Estimate) string {
	s := fmt.Sprintf("about %d input and %d output tokens", e.InputTokens, e.OutputTokens)
	if e.Cost > 0 {
		s += fmt.Sprintf(", about %.2f", e.Cost)
	}
	return s
}

func reattributeText(r reattributeResult) string {
	var b strings.Builder
	p := r.Plan
	fmt.Fprintf(&b, "%d document(s) read, %d judged against this machine's transcripts, %d unchanged\n", p.Documents, p.Judged, p.Unchanged)
	verb := map[bool]string{true: "moved", false: "would move"}[r.Action != "planned"]
	for _, m := range p.Retags {
		fmt.Fprintf(&b, "%s %s: %s → %s (in place, no extraction)\n", verb, m.Document, safeProject(m.From), safeProject(m.To))
	}
	for _, s := range p.Resends {
		names := make([]string, len(s.Projects))
		for i, n := range s.Projects {
			names[i] = safeProject(n)
		}
		fmt.Fprintf(&b, "re-send session %s (%s): %d record(s) to %s, %s", s.Session, s.Reason, s.Records, strings.Join(names, ", "), estimateText(s.Estimate))
		if s.KeptOut > 0 {
			fmt.Fprintf(&b, "; %d record(s) now kept out are not sent again", s.KeptOut)
		}
		b.WriteString("\n")
	}
	if len(p.Resends) > 0 {
		fmt.Fprintf(&b, "re-sends in all: %s\n", estimateText(p.Cost))
	}
	if r.Backup != "" {
		fmt.Fprintf(&b, "verified backup %s\n", r.Backup)
	}
	if len(r.Queued) > 0 {
		fmt.Fprintf(&b, "%d session(s) queued: the next jobs tick sends them again\n", len(r.Queued))
	}
	if r.Deferred > 0 {
		fmt.Fprintf(&b, "%d move(s) left to the next run (at most %d per run)\n", r.Deferred, maxRetags)
	}
	for _, h := range p.Held {
		fmt.Fprintf(&b, "left alone: session %s (%s)\n", h.Session, h.Reason)
	}
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "failed %s\n", f)
	}
	if r.Note != "" {
		b.WriteString(r.Note + "\n")
	}
	if len(p.Retags)+len(p.Resends) == 0 {
		b.WriteString("nothing to move\n")
	}
	return b.String()
}

// verifiedBackup takes a backup and verifies it before command deletes
// documents; its path, "" when the server is remote and the user answered
// backup=done (backedUpOnHost) after backing it up on its host.
func verifiedBackup(ctx context.Context, d paths.Dirs, cfg config.Config, command, resume string, backedUpOnHost bool) (string, error) {
	b, err := createBackup(ctx, nil)
	if err != nil {
		return "", err
	}
	if b.Skipped != "" {
		if backedUpOnHost {
			return "", nil
		}
		return "", &output.Error{Code: output.NeedsUser, Resume: resume + " --answer backup=done",
			Questions: []setup.Question{{ID: "backup", Required: true, Options: []setup.Option{{Value: "done", Label: "the server was backed up on its host"}},
				Prompt: "the server is remote, so no backup was taken here: back it up on its host, then answer backup=done"}},
			Message: command + " needs a backup first: " + b.Skipped + "; nothing was changed"}
	}
	// The first backup made the identity: read the secrets again.
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		return "", blocked(err)
	}
	_, _, ids, err := backupKeys(d, cfg, sec, false)
	if err != nil {
		return "", err
	}
	v, err := verifyArchive(ctx, d, cfg, ids, b.Path)
	if err != nil || !v.OK {
		if err == nil {
			err = fmt.Errorf("the backup's counts differ from its manifest")
		}
		return "", &output.Error{Code: output.Blocked, Message: "the backup " + b.Path + " could not be verified, nothing was changed: " + err.Error()}
	}
	return b.Path, nil
}
