package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/stats"
)

// retain resend-failed (issue 149): the sessions a failed retain or a
// given-up part names are sent again whole. The server accepts a part
// before its extraction LLM reads it: with a key the provider rejected,
// the part failed there and its turns are missing from memory, though
// still in the transcript.

const (
	// resendFailedSince: how far back a run looks by default, as doctor's
	// replace-unconfirmed check.
	resendFailedSince = 30 * 24 * time.Hour
	// sessionPrefixMin: the shortest prefix --session takes for an id,
	// what doctor shows of one.
	sessionPrefixMin = 8
	// failedPages: the failed operations read, 100 a page (the newest
	// first); a longer list is cut and says so.
	failedPages = retain.FailedPages
)

type resendFailedFlags struct {
	plan              bool
	since             string
	sessions          []string
	project           string
	dismiss           bool
	forgetProject     bool
	releaseHeld       bool
	all               bool     // with releaseHeld: every session held
	under             []string // with releaseHeld: the held turns of these directories alone
	allowSubscription bool
	allowPreview      bool
	answers           []string
}

func (f resendFailedFlags) resume() string {
	cmd := "backsight retain resend-failed"
	if f.since != "" {
		cmd += " --since " + f.since
	}
	for _, s := range f.sessions {
		cmd += " --session " + resumeWord(s)
	}
	if f.project != "" {
		cmd += " --project " + resumeWord(f.project)
	}
	if f.releaseHeld {
		cmd += " --release-held"
	}
	if f.all {
		cmd += " --all"
	}
	for _, d := range f.under {
		cmd += " --dir " + resumeWord(d)
	}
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

type resendFailedResult struct {
	Bank  string `json:"bank"`
	Since string `json:"since"`
	// Action: planned | nothing | done | dismissed | forgotten | resends_pending | resends_waiting | partial | refused (nothing read)
	Action string `json:"action"`
	// Dismissed: the sessions --dismiss records (planned: would record);
	// Forgotten: those whose project names --forget-project removes.
	Dismissed []string `json:"dismissed,omitempty"`
	Forgotten []string `json:"forgotten,omitempty"`
	// FailedRetains: the failed retains read since Since; Cut: the list
	// was longer than read (the oldest left out). GivenUp: the parts this
	// PC gave up unconfirmed since Since. HeldGone: the sessions a resync
	// held back since Since for a removed directory's turns.
	FailedRetains int               `json:"failed_retains"`
	Cut           bool              `json:"cut,omitempty"`
	GivenUp       int               `json:"given_up"`
	HeldGone      int               `json:"held_gone"`
	Plan          retain.FailedPlan `json:"plan"`
	Backup        string            `json:"backup,omitempty"`
	Queued        []string          `json:"queued"`
	Waiting       []string          `json:"waiting,omitempty"`
	Failed        []string          `json:"failed,omitempty"`
	Note          string            `json:"note,omitempty"`
}

func newRetainResendFailedCmd(e *env) *cobra.Command {
	var f resendFailedFlags
	cmd := &cobra.Command{
		Use:   "resend-failed",
		Short: "Send again whole the sessions whose parts failed on the server (a rejected LLM key)",
		Long: `Finds the sessions of this PC that the server failed to extract (its failed
retains, and the parts this PC gave up unconfirmed), and those whose turns
of a removed directory backsight held back, and sends each again
whole, from its transcript: its documents are deleted, then every turn
goes out once more, which costs extraction for the whole session. A
verified backup comes first; it waits for --answer resend=yes, and refuses
while the extraction LLM still fails. Running it again does nothing more.

--session limits it to the sessions named (a unique prefix of 8
characters or more will do). A session left alone because a directory of its turns was removed
goes with --project <name>: those of that directory's turns this PC sent
before go under that project, the others stay out of memory;
--forget-project removes such names. --dismiss stops naming a session,
here and in doctor, until it fails again. Neither sends anything.
--release-held sends the turns of a removed directory a session held back,
under today's rules (refused while their project is kept out of memory on
this PC); later resyncs of the session send them too. Never sent, they
alone go, and nothing is deleted on the server; a session a failure names
too is sent again whole, as above. --release-held --all releases every
session held, --dir <path> (repeatable) only the turns that ran in that
directory or under it; --plan lists the sessions and turns that would go.`,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := runResendFailed(cmd.Context(), f)
			return e.report("retain resend-failed", res, func() string { return resendFailedText(res) }, err)
		},
	}
	cmd.Flags().BoolVar(&f.plan, "plan", false, "list the sessions and what sending them again would cost, change nothing")
	cmd.Flags().StringVar(&f.since, "since", "", "look back to this day (YYYY-MM-DD; default: 30 days ago)")
	cmd.Flags().StringArrayVar(&f.sessions, "session", nil, "only this session (repeatable)")
	cmd.Flags().StringVar(&f.project, "project", "", "with --session: file the turns of its removed directories under this project")
	cmd.Flags().BoolVar(&f.dismiss, "dismiss", false, "with --session: stop naming these sessions until they fail again; nothing is sent")
	cmd.Flags().BoolVar(&f.forgetProject, "forget-project", false, "with --session: remove the project names --project recorded for these sessions; nothing is sent")
	cmd.Flags().BoolVar(&f.releaseHeld, "release-held", false, "with --session, --all or --dir: send the turns of a removed directory these sessions held back, under today's rules")
	cmd.Flags().BoolVar(&f.all, "all", false, "with --release-held: every session held back")
	cmd.Flags().StringArrayVar(&f.under, "dir", nil, "with --release-held: only the held turns that ran in this directory or under it (an absolute path; repeatable)")
	cmd.Flags().StringArrayVar(&f.answers, "answer", nil, "answer a question: resend=yes|no, backup=done (a remote server, backed up on its host)")
	cmd.Flags().BoolVar(&f.allowSubscription, "allow-subscription", false, "with the claude-code provider, let the extraction run on your Claude subscription")
	cmd.Flags().BoolVar(&f.allowPreview, "allow-preview", false, "with a Mistral Public Preview model, let these re-sends run on the current acknowledged scope")
	return cmd
}

func runResendFailed(ctx context.Context, f resendFailedFlags) (resendFailedResult, error) {
	res := resendFailedResult{Action: "planned", Queued: []string{}}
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
			return res, &output.Error{Code: output.Usage, Message: "unknown answer " + k + ": retain resend-failed asks resend and backup"}
		}
	}
	only := 0 // --project, --dismiss, --forget-project, --release-held: one at most
	for _, set := range []bool{f.project != "", f.dismiss, f.forgetProject, f.releaseHeld} {
		if set {
			only++
		}
	}
	bulk := f.releaseHeld && (f.all || len(f.under) > 0) // the sessions held, without --session
	switch {
	case (f.all || len(f.under) > 0) && !f.releaseHeld:
		return res, &output.Error{Code: output.Usage, Message: "--all and --dir go with --release-held"}
	case f.all && len(f.sessions) > 0:
		return res, &output.Error{Code: output.Usage, Message: "--release-held takes --all or --session, not both"}
	case only > 0 && len(f.sessions) == 0 && !bulk:
		return res, &output.Error{Code: output.Usage, Message: "--project, --dismiss, --forget-project and --release-held apply to the sessions named with --session (--release-held also takes --all or --dir)"}
	case only > 1:
		return res, &output.Error{Code: output.Usage, Message: "--project, --dismiss, --forget-project and --release-held go one at a time"}
	case (f.dismiss || f.forgetProject) && answers["resend"] != "":
		return res, &output.Error{Code: output.Usage, Message: "--dismiss and --forget-project send nothing: they take no --answer resend"}
	case f.project != "" && (strings.TrimSpace(f.project) != f.project || !validProject(f.project)):
		return res, &output.Error{Code: output.Usage, Message: "--project: one line, at most 64 characters, no control characters, no leading or trailing space"}
	}
	for i, d := range f.under {
		if !filepath.IsAbs(d) || strings.ContainsFunc(d, unicode.IsControl) {
			return res, &output.Error{Code: output.Usage, Message: "--dir " + d + ": an absolute path, as the turns' directories are recorded"}
		}
		f.under[i] = filepath.Clean(d)
	}
	for _, s := range f.sessions {
		if _, ok := retain.SessionOfDocument("conversation:" + s); !ok || strings.ContainsAny(s, `/\@#`) {
			return res, &output.Error{Code: output.Usage, Message: "--session " + s + ": not a session id"}
		}
	}
	since := now().Add(-resendFailedSince).UTC().Truncate(24 * time.Hour)
	if f.since != "" {
		if since, err = time.Parse("2006-01-02", f.since); err != nil {
			return res, &output.Error{Code: output.Usage, Message: "--since takes a day as YYYY-MM-DD: " + f.since}
		}
	}
	res.Since = since.Format("2006-01-02")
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
	if !f.plan && !f.dismiss && !f.forgetProject && answers["resend"] != "no" {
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
	if f.project != "" {
		if out, why := projectKeptOut(d, cfg, project.New(home, cfg.Projects.Transverse), f.project); out {
			return res, &output.Error{Code: output.Blocked, Message: "project " + f.project + " is kept out of memory on this PC (" + why + "): nothing was changed"}
		}
		if why, _ := fl.FoldKeptOut(f.project); why != "" {
			return res, &output.Error{Code: output.Blocked, Message: foldedOutText(cfg, f.project, why) + ": nothing was changed"}
		}
	}
	if f.dismiss || f.forgetProject {
		return recordOnly(ctx, f, fl, d, since, &res)
	}
	// As a re-attribution: never on a half-restored or half-updated
	// server, before the restore epoch is reconciled, or while retains
	// are queued (a late append to a deleted document comes back alone).
	if !f.plan {
		reconcile(ctx, fl)
	}
	// A plan changes nothing: with retains still queued (and nothing else
	// in the way) it still lists the sessions, then says why none can go.
	var queued retain.QueuedError
	if err := fl.ReattributionGuard(ctx); err != nil && (!f.plan || !errors.As(err, &queued)) {
		res.Action = "refused"
		return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	// Sent again while extraction still fails, each session would fail
	// once more.
	failing := extractionFailing(ctx, fl, d, cfg.Server.Bank)
	if failing != "" && !f.plan {
		res.Action = "refused"
		return res, &output.Error{Code: output.Blocked, Message: failing + "; nothing was changed: fix it first (backsight doctor)"}
	}
	prices := retain.PricesForLLM(cfg.LLM)
	plan := func() (retain.FailedPlan, error) {
		named, failures, err := failedSessions(ctx, fl, d.TelemetryDir(), since, f.sessions, bulk && len(f.sessions) == 0, &res)
		if err != nil {
			return retain.FailedPlan{}, err
		}
		fl.Failed = failures
		if f.project != "" {
			fl.NameGone = map[string]string{}
			for s := range named {
				fl.NameGone[s] = f.project
			}
		}
		if f.releaseHeld {
			fl.Release, fl.ReleaseUnder = map[string]bool{}, f.under
			for s := range named {
				fl.Release[s] = true
			}
		}
		resent, err := retain.FailedResends(d.State)
		if err != nil {
			return retain.FailedPlan{}, blocked(fmt.Errorf("the record of the sessions sent again cannot be read: %w", err))
		}
		dismissed, err := retain.DismissedFailures(d.State)
		if err != nil {
			return retain.FailedPlan{}, blocked(fmt.Errorf("the record of the sessions dismissed cannot be read: %w", err))
		}
		if err := readFolds(ctx, fl, d, cfg); err != nil {
			return retain.FailedPlan{}, err
		}
		docs, err := fl.Client.ListDocuments(ctx, cfg.Server.Bank)
		if err != nil {
			return retain.FailedPlan{}, blocked(err)
		}
		return fl.PlanFailedResends(named, resent, dismissed, docs, allConversations(home), prices), nil
	}
	p, err := plan()
	res.Plan = p
	if err != nil {
		return res, err
	}
	if f.releaseHeld {
		for _, h := range p.Held {
			if strings.HasPrefix(h.Reason, retain.HeldKeptOutToday) {
				res.Action = "refused"
				return res, &output.Error{Code: output.Usage, Message: "--release-held: session " + h.Session + ": " + h.Reason + "; nothing was changed"}
			}
		}
	}
	if f.plan {
		res.Note = failing
		if queued.N > 0 {
			return res, &output.Error{Code: output.Blocked, Message: fmt.Sprintf("%d operation(s) still queued on the server: nothing can be sent again until they ran, and this list may change by then", queued.N)}
		}
		return res, nil
	}
	if len(p.Resends) == 0 {
		res.Action = "nothing"
		return res, nil
	}
	deletes := slices.ContainsFunc(p.Resends, func(r retain.Resend) bool { return !r.ReleaseOnly })
	if answers["resend"] != "yes" {
		res.Action = "resends_pending"
		if answers["resend"] == "no" {
			return res, nil
		}
		label, prompt := "send them again whole", fmt.Sprintf("%d session(s) of this PC had parts fail on the server: send them again whole? Their documents are deleted first, then every turn goes out once more", len(p.Resends))
		if !deletes {
			label, prompt = "send the turns held back", fmt.Sprintf("%d session(s) of this PC held back turns of a removed directory, never sent: send those turns? Nothing is deleted on the server", len(p.Resends))
		}
		return res, &output.Error{Code: output.NeedsUser, Resume: f.resume() + " --answer resend=yes",
			Questions: []setup.Question{{ID: "resend", Required: true, Options: []setup.Option{
				{Value: "yes", Label: label, Cost: estimateText(p.Cost)},
				{Value: "no", Label: "leave them as they are"}},
				Prompt: prompt}},
			Message: fmt.Sprintf("%d session(s) wait for --answer resend=yes (%s); nothing was changed", len(p.Resends), estimateText(p.Cost))}
	}
	if cfg.LLM.Provider == "claude-code" && !f.allowSubscription {
		return res, &output.Error{Code: output.NeedsUser, Resume: f.resume() + " --allow-subscription",
			Message: "the claude-code provider extracts on your Claude subscription: add --allow-subscription to send these sessions again on it; nothing was changed"}
	}
	answered := map[string]bool{} // the sessions the cost was shown for: whether nothing of theirs is deleted
	for _, r := range p.Resends {
		answered[r.Session] = r.ReleaseOnly
	}
	// A release of turns never sent deletes nothing: no backup to take.
	if deletes {
		if res.Backup, err = verifiedBackup(ctx, d, cfg, "retain resend-failed", f.resume(), answers["backup"] == "done"); err != nil {
			return res, err
		}
	}
	l, note, err := acquireMaintenance(d, "retain resend-failed")
	if err != nil {
		return res, err
	}
	defer func() { _ = l.Release() }()
	res.Note = note
	// Under the lock: no flush runs, and nothing is queued on the server.
	if err := fl.ReattributionGuard(ctx); err != nil {
		return res, &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	if p, err = plan(); err != nil {
		return res, err
	}
	res.Plan = p
	for _, r := range p.Resends {
		releaseOnly, ok := answered[r.Session]
		switch {
		case !ok:
			continue // planned after the answer: its cost was not shown
		case releaseOnly != r.ReleaseOnly:
			// a release planned whole now (or the reverse): its plan was
			// not the one shown, nor its backup taken
			res.Failed = append(res.Failed, r.Session+": its plan changed since it was shown; nothing was changed for it")
			continue
		}
		var err error
		if f.releaseHeld {
			// recorded first: the jobs tick's resync reads it
			if err = retain.RecordReleasedHeld(d.State, r.Session, r.Release); err != nil {
				err = fmt.Errorf("the record of the sessions released cannot be written: %w", err)
			}
		}
		if err == nil {
			err = fl.ApplyResendNamed(ctx, r)
		}
		switch {
		case errors.Is(err, retain.ErrQueued):
			res.Waiting = append(res.Waiting, r.Session)
		case err != nil:
			res.Failed = append(res.Failed, r.Session+": "+err.Error())
		default:
			res.Queued = append(res.Queued, r.Session)
			if err := retain.RecordFailedResend(d.State, r.Session, now()); err != nil {
				res.Failed = append(res.Failed, r.Session+": sent again, but not recorded as such (a later run would send it again): "+err.Error())
			}
			// named again by its resync should it hold turns back still
			if err := retain.ForgetGoneHeld(d.State, []string{r.Session}); err != nil {
				res.Failed = append(res.Failed, r.Session+": sent again, but still named as held: "+err.Error())
			}
		}
	}
	switch {
	case len(res.Failed) > 0:
		res.Action = "partial"
		return res, &output.Error{Code: output.Partial, Resume: f.resume(),
			Message: fmt.Sprintf("%d session(s) failed (%s): run the same command again to finish", len(res.Failed), strings.Join(res.Failed, "; "))}
	case len(res.Waiting) > 0:
		res.Action = "resends_waiting"
		return res, &output.Error{Code: output.Blocked, Resume: f.resume(),
			Message: fmt.Sprintf("%d session(s) wait for the server's queue to empty, nothing was changed for them: run the same command again later", len(res.Waiting))}
	}
	res.Action = "done"
	return res, nil
}

// extractionFailing says why sending again now would fail once more: the
// hold jobs tick recorded, or the bank's latest finished retain failed
// with none completed since; "" otherwise (or when it cannot be read).
func extractionFailing(ctx context.Context, fl *retain.Flusher, d paths.Dirs, bank string) string {
	if hold := extractionHold(d, bank); hold != "" {
		return hold
	}
	failed, anyFailed, err := fl.Client.LatestOperation(ctx, bank, "failed", "retain")
	if err != nil || !anyFailed {
		return ""
	}
	completed, anyCompleted, err := fl.Client.LatestOperation(ctx, bank, "completed", "retain")
	if err != nil || anyCompleted && !failed.FinishedAt().After(completed.FinishedAt()) {
		return ""
	}
	return "the bank's latest extraction failed and none succeeded since"
}

// failedSessions names the sessions to send again, each with its latest
// failure: the conversation documents of the bank's failed retains
// updated since since, and those of the parts this PC gave up unconfirmed
// since then (telemetry), only those of only when it is set (each must be
// named). It counts them in res.
// failedSessions names the sessions to send again (session → its latest
// failure or hold since since), those of only alone when given, those held
// alone when heldOnly; failures: the latest failure of each session a
// failure names.
func failedSessions(ctx context.Context, fl *retain.Flusher, telemetryDir string, since time.Time, only []string, heldOnly bool, res *resendFailedResult) (named, failures map[string]time.Time, err error) {
	ops, complete, err := fl.Client.QueuedOperationsOf(ctx, fl.Bank, "failed", failedPages)
	if err != nil {
		return nil, nil, blocked(fmt.Errorf("the server's failed operations cannot be read: %w", err))
	}
	ev, err := stats.Load(telemetryDir, since, now())
	if err != nil {
		return nil, nil, blocked(fmt.Errorf("this PC's telemetry cannot be read: %w", err))
	}
	named, retains, givenUp := retain.NamedFailures(ops, ev, since)
	failures = maps.Clone(named)
	res.FailedRetains, res.Cut, res.GivenUp = retains, !complete, givenUp
	// and those a flush held back for a removed directory's turns
	held, err := retain.GoneHeld(fl.Dirs.State)
	if err != nil {
		return nil, nil, blocked(fmt.Errorf("the record of the sessions held for a removed directory cannot be read: %w", err))
	}
	if heldOnly {
		named = map[string]time.Time{}
	}
	for sid, at := range held {
		if !at.Before(since) {
			res.HeldGone++
			if at.After(named[sid]) {
				named[sid] = at
			}
		}
	}
	if len(only) == 0 {
		return named, failures, nil
	}
	kept := map[string]time.Time{}
	for _, s := range only {
		var ids []string
		for sid := range named {
			if sid == s || strings.HasPrefix(sid, s) {
				ids = append(ids, sid)
			}
		}
		switch {
		case slices.Contains(ids, s):
			ids = []string{s}
		case len(s) < sessionPrefixMin:
			return nil, nil, &output.Error{Code: output.Usage, Message: fmt.Sprintf("--session %s: give the whole id, or at least its first %d characters", s, sessionPrefixMin)}
		case len(ids) > 1:
			return nil, nil, &output.Error{Code: output.Usage, Message: fmt.Sprintf("--session %s: several sessions start so (%s): give more of the id", s, strings.Join(slices.Sorted(slices.Values(ids)), ", "))}
		case len(ids) == 0:
			return nil, nil, &output.Error{Code: output.Usage, Message: fmt.Sprintf("--session %s: no failed send or held session names it since %s (--since looks further back)", s, since.Format("2006-01-02"))}
		}
		kept[ids[0]] = named[ids[0]]
	}
	return kept, failures, nil
}

// recordOnly records the sessions of f as dismissed, or forgets the
// project names recorded for them (--plan: says it would), each named by
// a failure since since. It sends nothing, so nothing on the server is in
// its way; it writes under the maintenance lock, as a re-send does.
func recordOnly(ctx context.Context, f resendFailedFlags, fl *retain.Flusher, d paths.Dirs, since time.Time, res *resendFailedResult) (resendFailedResult, error) {
	named, _, err := failedSessions(ctx, fl, d.TelemetryDir(), since, f.sessions, false, res)
	if err != nil {
		return *res, err
	}
	sids := slices.Sorted(maps.Keys(named))
	if f.dismiss {
		res.Dismissed = sids
	} else {
		res.Forgotten = sids
	}
	if f.plan {
		return *res, nil
	}
	l, note, err := acquireMaintenance(d, "retain resend-failed")
	if err != nil {
		return *res, err
	}
	defer func() { _ = l.Release() }()
	res.Note = note
	if f.dismiss {
		if err := retain.DismissFailed(d.State, sids, now()); err != nil {
			return *res, fmt.Errorf("the record of the sessions dismissed cannot be written: %w", err)
		}
		if err := retain.ForgetGoneHeld(d.State, sids); err != nil {
			return *res, fmt.Errorf("the record of the sessions held cannot be written: %w", err)
		}
		res.Action = "dismissed"
		return *res, nil
	}
	if err := retain.ForgetGoneProjects(d.State, sids); err != nil {
		return *res, fmt.Errorf("the record of the projects named cannot be written: %w", err)
	}
	res.Action = "forgotten"
	return *res, nil
}

func resendFailedText(r resendFailedResult) string {
	if r.Action == "refused" {
		return "" // the error says why
	}
	var b strings.Builder
	p := r.Plan
	if len(r.Dismissed) > 0 || len(r.Forgotten) > 0 {
		verb := map[bool]string{true: "dismissed", false: "dismiss"}[r.Action == "dismissed"]
		for _, s := range r.Dismissed {
			fmt.Fprintf(&b, "%s session %s: no longer named, here or by doctor, until it fails again\n", verb, s)
		}
		verb = map[bool]string{true: "forgot", false: "forget"}[r.Action == "forgotten"]
		for _, s := range r.Forgotten {
			fmt.Fprintf(&b, "%s the projects named for session %s's removed directories\n", verb, s)
		}
		if r.Note != "" {
			b.WriteString(r.Note + "\n")
		}
		return b.String()
	}
	held := ""
	if r.HeldGone > 0 {
		held = fmt.Sprintf(", %d session(s) whose turns of a removed directory were held back", r.HeldGone)
	}
	fmt.Fprintf(&b, "since %s: %d failed retain(s) on the server, %d part(s) given up on this PC%s; %d session(s) named, %d not on this PC, %d already sent again, %d dismissed\n",
		r.Since, r.FailedRetains, r.GivenUp, held, p.Named, p.NotHere, p.Done, p.Dismissed)
	if r.Cut {
		fmt.Fprintf(&b, "the server holds more failed operations than read (%d): the oldest were left out\n", failedPages*100)
	}
	for _, s := range p.Resends {
		names := make([]string, len(s.Projects))
		for i, n := range s.Projects {
			names[i] = safeProject(n)
		}
		if s.ReleaseOnly {
			verb := map[bool]string{true: "released", false: "release"}[slices.Contains(r.Queued, s.Session)]
			fmt.Fprintf(&b, "%s session %s: %d held record(s) of removed directories to %s, %s; nothing is deleted on the server\n", verb, s.Session, s.Records, strings.Join(names, ", "), estimateText(s.Estimate))
			continue
		}
		verb := map[bool]string{true: "sent again", false: "send again"}[slices.Contains(r.Queued, s.Session)]
		fmt.Fprintf(&b, "%s session %s: %d record(s) to %s, %s", verb, s.Session, s.Records, strings.Join(names, ", "), estimateText(s.Estimate))
		if s.Gone > 0 && len(s.Named) > 0 {
			fmt.Fprintf(&b, "; %d of them from removed directories, under the project their turns were filed under or the one you named", s.Gone)
		} else if s.Gone > 0 {
			fmt.Fprintf(&b, "; %d of them from removed directories, under the project their turns were filed under", s.Gone)
		}
		if s.KeptOut > 0 {
			fmt.Fprintf(&b, "; %d record(s) kept out of memory are not sent", s.KeptOut)
		}
		b.WriteString("\n")
	}
	if len(p.Resends) > 0 {
		fmt.Fprintf(&b, "in all: %s\n", estimateText(p.Cost))
	}
	gone := false
	for _, h := range p.Held {
		// a reason names directories, from the transcript
		fmt.Fprintf(&b, "left alone: session %s (%s)\n", h.Session, strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, h.Reason))
		gone = gone || strings.HasPrefix(h.Reason, retain.HeldGone)
	}
	switch {
	case gone:
		fmt.Fprintf(&b, "a session left alone for a removed directory: backsight retain resend-failed --since %s --session <id> --dismiss stops naming it, its held turns staying out of memory; --session <id> --release-held sends them under today's rules (--release-held --all: every session held, --dir <path>: the turns of that directory); --session <id> --project <name> files under the project you name the turns of it this PC sent before\n", r.Since)
	case len(p.Held) > 0:
		fmt.Fprintf(&b, "a session left alone stays named, here and by doctor, until it goes or: backsight retain resend-failed --since %s --session <id> --dismiss\n", r.Since)
	}
	if r.Backup != "" {
		fmt.Fprintf(&b, "verified backup %s\n", r.Backup)
	}
	if len(r.Queued) > 0 {
		what := "sends their held turns"
		if slices.ContainsFunc(p.Resends, func(s retain.Resend) bool { return !s.ReleaseOnly && slices.Contains(r.Queued, s.Session) }) {
			what = "sends them again"
		}
		fmt.Fprintf(&b, "%d session(s) queued: the next jobs tick %s\n", len(r.Queued), what)
	}
	for _, f := range r.Failed {
		fmt.Fprintf(&b, "failed %s\n", f)
	}
	if r.Note != "" {
		b.WriteString(r.Note + "\n")
	}
	if len(p.Resends) == 0 {
		b.WriteString("nothing to send again\n")
	}
	return b.String()
}
