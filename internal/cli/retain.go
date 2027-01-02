package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

// now is the clock of retain commands; tests replace it.
var now = time.Now

// sendsConfigLoaded runs once a sending process read its sends
// generation, then its config; a test seam (a whole connect happening
// then), a no-op in the binary.
var sendsConfigLoaded = func() {}

func newRetainCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "retain", Short: "Send settled sessions to the memory", Args: cobra.NoArgs}
	cmd.AddCommand(newRetainFlushCmd(e), newRetainWaitingCmd(e), newRetainRetryCmd(e), newRetainBackfillCmd(e), newRetainReattributeCmd(e), newRetainResendFailedCmd(e), newRetainPurgeAgainCmd(e))
	return cmd
}

// newFlusher builds the flusher for this machine and records retain_since
// the first time live retain runs.
// Only jobs tick records retain_since (decision 0050); other callers use a
// transient boundary of now, so history stays with backfill either way.
// generation is sendsGeneration's, read before cfg and sec were: a
// connect that wrote another server's config since makes the flusher
// send nothing (-1: it never sends).
func newFlusher(d paths.Dirs, home string, cfg config.Config, sec config.Secrets, generation int, setSince bool, preview ...*consentpkg.Record) (*retain.Flusher, error) {
	if sec.PendingConsentRotation != nil {
		return nil, pendingConsentError(sec.PendingConsentRotation)
	}
	if err := retain.PendingRotationHold(d); err != nil {
		return nil, blocked(err)
	}
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 60*time.Second)
	if err != nil {
		return nil, blocked(err)
	}
	machine, err := retain.MachineID(d.State)
	if err != nil {
		return nil, blocked(err)
	}
	idx, err := retain.LoadSentIndex(d.SentIndexDir())
	if err != nil {
		return nil, blocked(err)
	}
	since := now().UTC().Truncate(time.Second)
	var joined *state.RemoteServer
	if setSince {
		err = state.Update(d, "jobs tick", func(s *state.State) error {
			if s.RetainSince == nil {
				s.RetainSince = &since
			}
			since, joined = *s.RetainSince, s.RemoteServer
			return nil
		})
	} else if st, lerr := state.Load(d.StateFile()); lerr == nil {
		if st.RetainSince != nil {
			since = *st.RetainSince
		}
		joined = st.RemoteServer
	} else {
		err = lerr
	}
	if err != nil {
		return nil, blocked(err)
	}
	// A client checks it still reaches the server it joined (decision 0073).
	serverID := ""
	if joined != nil && cfg.Server.Mode == "remote" {
		serverID = joined.ID
	}
	res := resolverFor(home, cfg)
	var previewScope *consentpkg.Record
	if len(preview) > 0 {
		previewScope = preview[0]
	}
	allowPreview := previewScope != nil && previewScope.Acknowledged && previewScope.Model == cfg.LLM.Model
	return &retain.Flusher{Client: cl, Bank: cfg.Server.Bank, Dirs: d, Resolver: res, FoldKeptOut: foldKeptOut(d, home, cfg),
		Exclude: cfg.Privacy.ExcludePaths, Headless: cfg.Privacy.SkipsEntrypoint, MachineID: machine, Version: buildinfo.Version, Now: now, RetainSince: since, Index: idx,
		ServerID: serverID, SendsGeneration: generation, LLM: cfg.LLM, Remote: cfg.Server.Mode == "remote", PreviewModel: cfg.LLM.Model, AllowPreview: allowPreview, PreviewScope: previewScope,
		Append: retain.AppendGate{MinChars: cfg.Retain.AppendMinChars, MaxWait: cfg.Retain.AppendMaxWaitDuration()},
		// A rebuilt subagent report follows SubagentStop's rules (issue 285).
		Outbox: notesOutboxFor(d, home, cfg), NoReports: !cfg.Components.Write, ReportMinChars: cfg.Hooks.SubagentReportMinChars, ReportProject: func(cwd string) string {
			return retain.CanonicalProject(cfg.Projects.Transverse, res.WithoutAliases().Project(cwd))
		},
		Attribution: attributor(d, cfg, res), Harnesses: conversationReaders()}, nil
}

// attributor applies the path rule with this configuration (decision 0072).
func attributor(d paths.Dirs, cfg config.Config, res *project.Resolver) retain.Attributor {
	return retain.Attributor{Resolver: res, Transverse: cfg.Projects.Transverse, Owners: cfg.Projects.OwnOwners, Deny: cfg.Projects.DenyOwners,
		Exclude: cfg.Privacy.ExcludePaths, Dir: d.AttributionDir(), Harnesses: conversationReaders()}
}

// attributionEvent is the telemetry of one recorded turn.
func attributionEvent(e retain.TurnEntry) telemetry.Attribution {
	return telemetry.Attribution{Turn: e.Turn, Subagent: e.Subagent(), Base: e.Base, Applied: e.Applied, PathRule: e.PathRule, Source: e.Source}
}

// transcripts lists the session transcripts of this machine's Claude Code,
// in the profile backsight is wired to (wiredProfile): CLAUDE_CONFIG_DIR
// when set (a hook, or the user's shell), else the profile client install
// recorded, else ~/.claude.
func transcripts(home string) []string { return conversations(home, claudeCode) }

// A flush to retry is "retry": "queued" is a note or report put in the
// outbox, which is the normal path.
var telemetryStatus = map[string]string{retain.Sent: "ok", retain.Retry: "retry", retain.Quarantined: "quarantined"}

// flushAll runs the flusher over every transcript and logs telemetry for
// what was attempted. The extraction hold jobs tick recorded holds every
// send (retain flush, the session end's detached flush): only the tick
// probes the provider and lifts it.
func flushAll(cmd *cobra.Command, f *retain.Flusher, files []string, opt retain.Options, d paths.Dirs) []retain.Result {
	if f.Hold == "" {
		f.Hold = extractionHold(d, f.Bank)
	}
	tw := telemetry.New(d.State, telemetry.Common{BinaryVersion: buildinfo.Version, Client: flusherHarness(f).ID()})
	var out []retain.Result
	for _, file := range files {
		start := time.Now()
		r := f.FlushFile(cmd.Context(), file, opt)
		if r.Status == retain.Retry && r.FailedDocument == "" && len(r.Documents) == 0 && !r.NeedsFix && f.CaughtUp(file) {
			// Failed before sending (a hold, a restore, sends started
			// over) on a session that had nothing left to send: there was
			// nothing to retry. No retry is logged (no later line would
			// supersede it, and the dashboard would read the session as
			// waiting for ever), and the run goes on to the sessions that
			// do wait, whose flush meets the same failure and logs it.
			r.Status, r.Detail, r.Stop = retain.Nothing, "", false
		}
		for _, ev := range retainEvents(r, int(time.Since(start).Milliseconds())) {
			tw.Emit(ev)
		}
		if len(r.Unknown) > 0 {
			tw.Emit(telemetry.Raw{Name: "transcript_unknown", Fields: map[string]any{"types": r.Unknown}})
		}
		reportUnconfirmed(d.State, cmd.ErrOrStderr(), r)
		if len(r.Turns) > 0 {
			sw := telemetry.New(d.State, telemetry.Common{Session: r.Session, BinaryVersion: buildinfo.Version, Client: flusherHarness(f).ID()})
			for _, t := range r.Turns {
				sw.Emit(attributionEvent(t))
			}
		}
		out = append(out, r)
		if r.Stop {
			break // the server or setup is failing: the next run retries
		}
	}
	return out
}

// harnessFiles are the conversations of one harness.
type harnessFiles struct {
	adapter harness.Adapter
	files   []string
}

// harnessConversations are claude, the Claude Code conversations the
// caller listed, then the conversations of every other registered
// harness, in registration order.
func harnessConversations(home string, claude []string) []harnessFiles {
	out := []harnessFiles{{claudeCode, claude}}
	for _, a := range harness.All() {
		if a.ID() != harness.ClaudeCode {
			out = append(out, harnessFiles{a, conversations(home, a)})
		}
	}
	return out
}

// flusherHarness is the harness whose conversations f reads (Claude
// Code's when it names none).
func flusherHarness(f *retain.Flusher) retain.Identity {
	if f.Harness == nil {
		return retain.DefaultHarness()
	}
	return f.Harness
}

// flushHarnesses is flushAll over each harness's conversations, read with
// its adapter, until a flush stops the run.
func flushHarnesses(cmd *cobra.Command, f *retain.Flusher, groups []harnessFiles, opt retain.Options, d paths.Dirs) []retain.Result {
	defer func(h retain.Harness) { f.Harness = h }(f.Harness)
	// First, whatever stops the sends: a directory can be removed before
	// they resume.
	for _, g := range groups {
		f.Harness = g.adapter
		for _, file := range g.files {
			f.SeeDirs(file)
		}
	}
	var out []retain.Result
	for _, g := range groups {
		if len(out) > 0 && out[len(out)-1].Stop {
			break
		}
		f.Harness = g.adapter
		out = append(out, flushAll(cmd, f, g.files, opt, d)...)
	}
	return out
}

// reportUnconfirmed reports the replacing parts a flush gave up on
// unconfirmed, retain.PendingLimit after their send
// (retain.Result.Unconfirmed): one replace_unconfirmed event each, and a
// line on errw (the scheduler's log for a tick). Their records may be lost
// on the server; verify --live compares. The event carries the session in
// the writer's common field (telemetry.Raw cannot set it), which doctor's
// replace-unconfirmed check names.
func reportUnconfirmed(stateDir string, errw io.Writer, r retain.Result) {
	if len(r.Unconfirmed) == 0 {
		return
	}
	tw := telemetry.New(stateDir, telemetry.Common{Session: r.Session, BinaryVersion: buildinfo.Version})
	for _, u := range r.Unconfirmed {
		tw.Emit(telemetry.Raw{Name: "replace_unconfirmed", Fields: map[string]any{"document": u.Document, "reason": u.Reason}})
		_, _ = fmt.Fprintf(errw, "backsight: session %s: %s was never confirmed on the server (%s); backsight verify --live compares it\n", r.Session, u.Document, u.Reason)
	}
}

// retainEvents are one flush's telemetry: one event per document it wrote
// (a session's records of each project have their own document, decision
// 0071 C2a), then one for the document whose send failed, or for the
// session's home document when the flush failed before sending (reading
// the server's position). ms is the whole flush's duration.
func retainEvents(r retain.Result, ms int) []telemetry.Retain {
	var out []telemetry.Retain
	for _, d := range r.Documents {
		if d != r.FailedDocument {
			out = append(out, telemetry.Retain{Document: d, Items: 1, Status: "ok", MS: ms})
		}
	}
	st, ok := telemetryStatus[r.Status]
	switch {
	case r.FailedDocument != "" && st == "ok":
		st = "retry" // partly sent: the rest waits for the next run
	case !ok || st == "ok":
		return out
	}
	doc := r.FailedDocument
	if doc == "" {
		doc = "conversation:" + r.Session
	}
	return append(out, telemetry.Retain{Document: doc, Items: 1, Status: st, MS: ms})
}

// noteEvents are a notes flush's telemetry: one retain event per note it
// tried, with a conversation flush's statuses (telemetryStatus): ok with
// the send's duration, quarantined when set aside, retry for the note whose
// failure stopped the flush (it stays queued). A note the hook logged
// queued thus ends ok once a flush sends it.
func noteEvents(fr retain.FlushResult) []telemetry.Retain {
	out := make([]telemetry.Retain, 0, len(fr.Outcomes))
	for _, o := range fr.Outcomes {
		if st, ok := telemetryStatus[o.Status]; ok && o.Document != "" {
			out = append(out, telemetry.Retain{Document: o.Document, Items: 1, Status: st, MS: o.MS})
		}
	}
	return out
}

// emitNoteEvents logs a notes flush's noteEvents.
func emitNoteEvents(stateDir string, fr retain.FlushResult) {
	tw := telemetry.New(stateDir, telemetry.Common{BinaryVersion: buildinfo.Version})
	for _, ev := range noteEvents(fr) {
		tw.Emit(ev)
	}
	for _, sk := range fr.Skipped { // as SubagentStop counts the reports it drops
		tw.Emit(telemetry.Raw{Name: "subagent_report_skipped", Fields: map[string]any{"length": sk.Length, "agent_type": sk.AgentType, "at": "flush"}})
	}
}

type flushReport struct {
	Results []retain.Result `json:"results"`
	Counts  map[string]int  `json:"counts"`
	Epoch   string          `json:"epoch,omitempty"`
}

// reconcile brings the cursors to the bank's restore epoch before any flush
// (decision 0044); when it cannot, the flusher holds every session until a
// later run. It returns a line for the report, "" when nothing changed.
func reconcile(ctx context.Context, f *retain.Flusher) string {
	rec, err := f.Reconcile(ctx)
	switch {
	case err != nil:
		return "held: " + err.Error()
	case rec.From == rec.To:
		return ""
	}
	line := fmt.Sprintf("restore epoch %d -> %d: %d session(s) resume from the server", rec.From, rec.To, len(rec.Resend))
	if len(rec.Purged) > 0 {
		line += fmt.Sprintf(", %d purged document(s) the server held again purged again", len(rec.Purged))
	}
	if len(rec.Reports) > 0 {
		line += fmt.Sprintf(", %d subagent report(s) queued again", len(rec.Reports))
	}
	return line
}

func reportFlush(results []retain.Result) (flushReport, error) {
	rep := flushReport{Counts: map[string]int{}}
	var failed error
	for _, r := range results {
		rep.Counts[r.Status]++
		if r.Status != retain.Nothing && r.Status != retain.Backfill {
			rep.Results = append(rep.Results, r)
		}
		if r.Status == retain.Retry && failed == nil {
			failed = &output.Error{Code: output.Partial, Message: "some sessions could not be sent now; the next jobs tick retries them"}
		}
		if r.NeedsFix {
			failed = &output.Error{Code: output.Blocked, Message: "the server refused backsight (" + r.Detail + "): run backsight doctor"}
		}
	}
	return rep, failed
}

func flushText(rep flushReport) string {
	var b strings.Builder
	for _, r := range rep.Results {
		fmt.Fprintf(&b, "%-11s %s", r.Status, r.Session)
		if r.Records > 0 {
			fmt.Fprintf(&b, " (%s, %d records, segment %d)", r.Project, r.Records, r.Segment)
		}
		if r.Detail != "" {
			fmt.Fprintf(&b, ": %s", r.Detail)
		}
		b.WriteString("\n")
	}
	var parts []string
	for _, s := range []string{retain.Sent, retain.Waiting, retain.Nothing, retain.Backfill, retain.OptedOut, retain.Retry, retain.Quarantined, retain.Held, retain.Locked, retain.Maintenance} {
		if n := rep.Counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	if len(parts) == 0 {
		parts = []string{"no transcript"}
	}
	if rep.Epoch != "" {
		parts = append(parts, rep.Epoch)
	}
	b.WriteString(strings.Join(parts, ", ") + "\n")
	return b.String()
}

func newRetainFlushCmd(e *env) *cobra.Command {
	var session string
	var allowPreview bool
	cmd := &cobra.Command{
		Use:   "flush",
		Short: "Send the unsent turns of every session (or one) now, without the 30-minute wait",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			generation := sendsGeneration(d) // before the config it goes with
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			sendsConfigLoaded()
			var previewScope *consentpkg.Record
			if session != "" {
				previewScope, err = requirePreviewBulk(d, cfg, allowPreview, "backsight retain flush --session "+resumeWord(session))
				if err != nil {
					return err
				}
			}
			f, err := newFlusher(d, home, cfg, sec, generation, false, previewScope)
			if err != nil {
				return err
			}
			groups := harnessConversations(home, transcripts(home))
			opt := retain.Options{Force: true}
			if session != "" {
				found := false
				for i, g := range groups {
					var match []string
					for _, file := range g.files {
						if g.adapter.SessionOf(file) == session {
							match = append(match, file)
						}
					}
					groups[i].files, found = match, found || len(match) > 0
				}
				if !found {
					return &output.Error{Code: output.Usage, Message: "no transcript for session " + session}
				}
				opt.IgnoreSince = true
			}
			epoch := reconcile(cmd.Context(), f)
			rep, failed := reportFlush(flushHarnesses(cmd, f, groups, opt, d))
			rep.Epoch = epoch
			return e.report("retain flush", rep, func() string { return flushText(rep) }, failed)
		},
	}
	cmd.Flags().StringVar(&session, "session", "", "flush only this session id (even one older than live retain)")
	cmd.Flags().BoolVar(&allowPreview, "allow-preview", false, "accept this forced historical flush on the current acknowledged Mistral Public Preview scope")
	return cmd
}

// waitingReport is what retain waiting lists: the sessions with records
// left to send and the notes in the outbox.
type waitingReport struct {
	Sessions         []retain.Waiter `json:"sessions"`
	NotesQueued      int             `json:"notes_queued"`
	NotesQuarantined int             `json:"notes_quarantined"`
}

func waitingText(r waitingReport) string {
	var b strings.Builder
	if len(r.Sessions) == 0 && r.NotesQueued+r.NotesQuarantined == 0 {
		return "nothing waits on this PC\n"
	}
	for _, w := range r.Sessions {
		switch w.Reason {
		case retain.WaitQuarantined:
			fmt.Fprintf(&b, "%-38s set aside after the server refused it: backsight retain retry-quarantine --session %s\n", w.Session, w.Session)
		case retain.WaitNotSettled:
			fmt.Fprintf(&b, "%-38s still being written (last turn %s ago): it is sent %s after its last turn\n", w.Session, w.Idle.Round(time.Minute), retain.SettleAfter)
		case retain.WaitFold:
			fmt.Fprintf(&b, "%-38s its project is folded into one that may be kept out of memory on this PC (%s): it is sent once it is not\n", w.Session, w.Detail)
		case retain.WaitAppend:
			fmt.Fprintf(&b, "%-38s %s: a jobs tick sends it once either is reached, and it goes at once when the session ends\n", w.Session, w.Detail)
		default:
			fmt.Fprintf(&b, "%-38s settled (last turn %s ago): the next jobs tick sends it\n", w.Session, w.Idle.Round(time.Minute))
		}
	}
	if r.NotesQueued > 0 {
		fmt.Fprintf(&b, "%s queued in the outbox: the next jobs tick sends them\n", plural(r.NotesQueued, "note"))
	}
	if r.NotesQuarantined > 0 {
		fmt.Fprintf(&b, "%s set aside: backsight retain retry-quarantine --notes\n", plural(r.NotesQuarantined, "note"))
	}
	return b.String()
}

func newRetainWaitingCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "waiting",
		Short: "List the sessions and notes waiting on this PC, with why (no server call)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			f, err := newFlusher(d, home, cfg, sec, sendsGeneration(d), false)
			if err != nil {
				return err
			}
			rep := waitingReport{Sessions: f.Waiting(allConversations(home))}
			if rep.Sessions == nil {
				rep.Sessions = []retain.Waiter{}
			}
			ob := notesOutbox(d)
			if rep.NotesQueued, err = ob.Pending(); err != nil {
				return blocked(err)
			}
			if rep.NotesQuarantined, err = ob.Quarantined(); err != nil {
				return blocked(err)
			}
			return e.emit("retain waiting", rep, func() string { return waitingText(rep) })
		},
	}
}

type retryResult struct {
	Sessions []string `json:"sessions"`
	Notes    int      `json:"notes"`
}

func newRetainRetryCmd(e *env) *cobra.Command {
	var session string
	var notesOnly bool
	var allowPreview bool
	cmd := &cobra.Command{
		Use:   "retry-quarantine",
		Short: "Give quarantined sessions and notes another try on the next flush",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			cfg, err := config.Load(d.ConfigFile(), d, home)
			if errors.Is(err, fs.ErrNotExist) {
				cfg = config.Default(d, home) // a legacy home has no Preview model
			} else if err != nil {
				return blocked(err)
			}
			resume := "backsight retain retry-quarantine"
			if session != "" {
				resume += " --session " + resumeWord(session)
			}
			if notesOnly {
				resume += " --notes"
			}
			if _, err := requirePreviewBulk(d, cfg, allowPreview, resume); err != nil {
				return err
			}
			var res retryResult
			if !notesOnly {
				if res.Sessions, err = retain.ReleaseQuarantine(d.CursorsDir(), session); err != nil {
					return blocked(err)
				}
			}
			if session == "" {
				if res.Notes, err = notesOutbox(d).Requeue(); err != nil {
					return blocked(err)
				}
			}
			if res.Sessions == nil {
				res.Sessions = []string{}
			}
			return e.emit("retain retry-quarantine", res, func() string {
				return fmt.Sprintf("%d session(s) will resync from the server, %d note(s) queued again; they go out on the next flush or tick\n", len(res.Sessions), res.Notes)
			})
		},
	}
	cmd.Flags().StringVar(&session, "session", "", "only this session")
	cmd.Flags().BoolVar(&notesOnly, "notes", false, "only the notes")
	cmd.Flags().BoolVar(&allowPreview, "allow-preview", false, "accept re-arming this historical resend on the current acknowledged Mistral Public Preview scope")
	return cmd
}
