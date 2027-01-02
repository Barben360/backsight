package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/machines"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/selfcheck"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

func newJobsCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "jobs", Short: "Periodic jobs run by the OS scheduler", Args: cobra.NoArgs}
	cmd.AddCommand(logJob(e, newJobsTickCmd(e)), logJob(e, newJobsMaintainCmd(e)), newJobsInstallCmd(e), newJobsUninstallCmd(e), newJobsRefreshCmd(e), newJobsStartCmd(e))
	// The scheduler runs them (on Windows, on a headless console teed to the job log).
	return setLook(cmd, lookPlain)
}

type tickResult struct {
	Status   string             `json:"status"` // done | skipped | partial | failed
	Reason   string             `json:"reason,omitempty"`
	Sessions map[string]int     `json:"sessions,omitempty"`
	Notes    retain.FlushResult `json:"notes"`
	Backfill string             `json:"backfill,omitempty"`
	// Import: queued folder imports sent this tick (sent, left, paused).
	Import     string `json:"import,omitempty"`
	importSent int
	// Extraction: why nothing was sent, while the server's extraction LLM
	// fails (extractionGate); "" while sends go out.
	Extraction string   `json:"extraction,omitempty"`
	Index      string   `json:"index,omitempty"` // entity index: rebuilt | failed: <why>
	Epoch      string   `json:"epoch,omitempty"` // restore epoch reconcile (decision 0044)
	Pruned     []string `json:"briefings_pruned,omitempty"`
	Families   string   `json:"families,omitempty"` // project families: recomputed | failed: <why>
	// Purges: the look for purged documents an older client wrote again
	// (backsight issue 5), "" when it found none.
	Purges string `json:"purges,omitempty"`
	// Binary: the self-check of this binary, made on its first tick
	// (verified | unsigned | failed; SPEC §11.1).
	Binary string `json:"binary,omitempty"`
	// Server: the start of a server whose private address came after
	// Docker started it (startLateServer), "" when none was needed.
	Server string `json:"server,omitempty"`
	// Feedback: what the settle of the feedback journal decided.
	Feedback feedback.SettleResult `json:"feedback"`
	// Unhidden: the hidden observations the server rewrote or dropped
	// since, no longer marked hidden (checkHidden).
	Unhidden int `json:"unhidden,omitempty"`
	// History: the import of earlier history (importInTick), "" once done
	// or with feedback off.
	History string `json:"history,omitempty"`
	// SharedUp: this machine's counts were sent to the server for the
	// other machines; SharedMachines: how many other machines' counts the
	// local cache holds; SharedSkipped: fetched documents that did not
	// parse; SharedError: why sharing failed, "" when it did not
	// (shareLedger).
	SharedUp       bool   `json:"shared_up,omitempty"`
	SharedMachines int    `json:"shared_machines,omitempty"`
	SharedSkipped  int    `json:"shared_skipped,omitempty"`
	SharedError    string `json:"shared_error,omitempty"`
	// MetricsUp: this PC's daily figures were sent to the server this tick
	// (publishMetrics); MetricsDays and MetricsBytes: their size;
	// MetricsWaiting: the index was not caught up, the next tick retries;
	// MetricsEmpty: the index holds no complete day yet;
	// MetricsFailure: the class of a failed publish (compute, budget,
	// server, too_large), never an error's text; MetricsError: the publish
	// record could not be written.
	MetricsUp      bool   `json:"metrics_up,omitempty"`
	MetricsDays    int    `json:"metrics_days,omitempty"`
	MetricsBytes   int    `json:"metrics_bytes,omitempty"`
	MetricsWaiting bool   `json:"metrics_waiting,omitempty"`
	MetricsEmpty   bool   `json:"metrics_empty,omitempty"`
	MetricsFailure string `json:"metrics_failure,omitempty"`
	MetricsError   string `json:"metrics_error,omitempty"`
	// MetricsFetched and MetricsIgnored: the other PCs' documents the
	// fetch cached and refused; MetricsFetchError: the class of a failed
	// fetch (server, budget, cache), never an error's text.
	MetricsFetched    int    `json:"metrics_fetched,omitempty"`
	MetricsIgnored    int    `json:"metrics_ignored,omitempty"`
	MetricsFetchError string `json:"metrics_fetch_error,omitempty"`
	// metricsDropped: what the write cap left out of the document.
	metricsDropped machines.Dropped
	// metricsIndex: the index line of the publish's catch-up, when it ran
	// one (the tick's own is then skipped: one catch-up per tick).
	metricsIndex string
	// MetricsIndex: the catch-up of the metrics index, run on every way
	// out of the tick (tickIndex).
	MetricsIndex string `json:"metrics_index,omitempty"`
	MS           int    `json:"ms"`

	// BriefingTriggers: the briefing pages given the refresh floor, on the
	// first tick of a binary version, floor, request, bank or restore epoch
	// (tickBriefingTriggers).
	BriefingTriggers string `json:"briefing_triggers,omitempty"`
	// States: what the check of the state memories against GitHub found
	// or retired (statesCheckInTick), "" when it did not run or found
	// nothing.
	States string `json:"states,omitempty"`
}

// clientSetupFailed is the tick's reason when its client cannot be set up
// (the sent index or the machine id unreadable, state.json not
// writable): a fixed text, the error goes to stderr or the envelope.
const clientSetupFailed = "the client could not be set up"

// reachCheckTimeout bounds the tick's one health call.
const reachCheckTimeout = 5 * time.Second

func newJobsTickCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "tick",
		Short: "Send settled sessions and queued notes (every 15 minutes)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			d, home, err := machine()
			if err != nil {
				return err
			}
			// Before the config it goes with: a connect between the two
			// (or during startLateServer below) stops this tick's sends.
			generation := sendsGeneration(d)
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			sendsConfigLoaded()
			tw := telemetry.New(d.State, telemetry.Common{BinaryVersion: buildinfo.Version})
			res := tickResult{Status: "done"}
			// Every way out goes through finish: the metrics index catches up
			// first, so that the tick's own job event waits for the next one.
			// publishFigures: the sharing step cleared the publish of the daily
			// figures; it runs in finish, with the tick's one catch-up of the
			// metrics index (its own when it is due, else tickIndex's).
			publishFigures := false
			// listing: the tick's one look at the control bank, for the shared
			// counts and the other PCs' daily figures.
			listing := &controlListing{}
			var f *retain.Flusher
			finish := func(failed error) error {
				if publishFigures && f != nil && otherServer(d, cfg) == nil && f.StartedOver() == nil {
					res.applyMetrics(publishMetrics(cmd.Context(), f.Client, d, home, cfg, f.MachineID, now()))
					// Also on a server-only host, which publishes nothing.
					// On a publish day the publish's own catch-up already
					// ran (res.metricsIndex): this fetch is ingested one tick
					// late, by design (one catch-up per tick).
					res.applyFetch(fetchMetrics(cmd.Context(), f.Client, listing, d, cfg, f.MachineID, now()))
				}
				if res.MetricsIndex = res.metricsIndex; res.MetricsIndex == "" {
					res.MetricsIndex = tickIndex(cmd.Context(), d, home)
				}
				res.MS = int(time.Since(start).Milliseconds())
				tw.Emit(telemetry.Job{Name: "tick", Status: res.Status, MS: res.MS,
					Details: map[string]any{"sessions": res.Sessions, "notes_sent": res.Notes.Sent, "notes_kept": res.Notes.Kept, "reason": res.Reason, "epoch": res.Epoch, "purges": res.Purges, "server": res.Server, "unhidden": res.Unhidden, "history": res.History, "import_sent": res.importSent,
						"shared_up": res.SharedUp, "shared_machines": res.SharedMachines, "shared_skipped": res.SharedSkipped, "shared_error": res.SharedError,
						"metrics_up": res.MetricsUp, "metrics_days": res.MetricsDays, "metrics_bytes": res.MetricsBytes, "metrics_failure": res.MetricsFailure,
						"metrics_fetched": res.MetricsFetched, "metrics_ignored": res.MetricsIgnored, "metrics_fetch_error": res.MetricsFetchError}})
				return e.report("jobs tick", res, func() string { return tickText(res) }, failed)
			}

			l, err := state.TryAcquire(filepath.Join(d.LocksDir(), "job-tick.lock"), "jobs tick")
			var held *state.HeldError
			switch {
			case errors.As(err, &held) && held.Stale && state.BreakStale(held) == nil:
				if l, err = state.TryAcquire(filepath.Join(d.LocksDir(), "job-tick.lock"), "jobs tick"); err != nil {
					res.Status, res.Reason = "skipped", "another tick is running"
					return finish(nil)
				}
			case err != nil:
				res.Status, res.Reason = "skipped", "another tick is running"
				return finish(nil)
			}
			defer func() { _ = l.Release() }()
			if state.MaintenanceHeld(d.MaintenanceLock()) {
				res.Status, res.Reason = "skipped", "maintenance in progress"
				return finish(nil)
			}
			// After the maintenance check: it writes state.json, whose lock
			// update apply needs to record the new binary.
			res.Binary = ensureSelfCheck(d)
			res.Feedback = settleFeedback(d, home, cfg, tw) // local only: before the server start, which can wait
			// The ledger the tick's later steps read (hidings, the shared
			// upload, the history import): read once, at the first of them,
			// and again only after the hidden check journaled, so that a
			// ledger.db that cannot be read logs one fallback per tick, not
			// one per step.
			ledger := tickLedger(d, cfg, tw)
			if err := recombineShared(d, cfg, retain.ReadMachineID(d.State), now()); err != nil {
				tw.Emit(telemetry.FeedbackError(telemetry.FeedbackReasonSharedCombine))
			}
			// First: a server left down at boot makes every send below fail.
			sctx, scancel := context.WithTimeout(cmd.Context(), serverCheckTimeout)
			res.Server = startLateServer(sctx, d, cfg)
			scancel()

			f, err = newFlusher(d, home, cfg, sec, generation, true)
			if err != nil {
				res.Status, res.Reason = "failed", clientSetupFailed
				return finish(err)
			}
			// One look whether the server answers, for doctor's server-reach
			// check and the session banner (the hooks record only recalls).
			hctx, hcancel := context.WithTimeout(cmd.Context(), reachCheckTimeout)
			_, herr := f.Client.Health(hctx)
			hcancel()
			// Lifts the hidings the server made moot, then shares this
			// machine's counts with its other machines (shareTickBudget):
			// only on a server that answers and is the one this PC joined
			// (another one holds none of its memories, which would read as
			// gone), and while this PC's sends have not started over for
			// another server since the tick began (connect: the client is
			// the old server's).
			feedbackSteps := func() {
				if !cfg.Feedback.Enabled || herr != nil || otherServer(d, cfg) != nil || f.StartedOver() != nil {
					return
				}
				if res.Unhidden = checkHidden(cmd.Context(), f.Client, cfg.Server.Bank, ledger.read, d.FeedbackDir(), now()); res.Unhidden > 0 {
					ledger.again() // the upload and the import see the lifts
				}
				sctx, cancel := context.WithTimeout(cmd.Context(), shareTickBudget)
				defer cancel()
				var err error
				if res.SharedUp, res.SharedMachines, res.SharedSkipped, err = shareLedgerListed(sctx, f.Client, listing, d, cfg, f.MachineID, now(), ledger.read); err != nil {
					res.SharedError = err.Error()
				}
				publishFigures = true
			}
			groups := harnessConversations(home, transcripts(home))
			files := filesOf(groups)
			if !cfg.Components.Write { // migration flag: another integration writes (SPEC §5 exclusivity)
				recordReach(d, cfg, herr)
				state.RecordWaiting(d, f.UnsentSessions(files))
				res.Status, res.Reason = "skipped", "components.write is off"
				if cfg.Components.Read {
					res.Index = refreshIndex(cmd.Context(), d, cfg.Server.Bank, f.Client)
				}
				feedbackSteps()
				// Nothing is written to another server, nor to the old one
				// once connect started this PC's sends over.
				if otherServer(d, cfg) == nil && f.StartedOver() == nil {
					res.Pruned = pruneBriefings(cmd.Context(), cfg.Server.Bank, briefingFor(cfg), f.Client)
					res.BriefingTriggers = tickBriefingTriggers(cmd.Context(), d, cfg, f.Client, tw)
				}
				res.History = importInTick(cmd.Context(), d, home, cfg, ledger.read)
				pruneSessions(d)
				return finish(nil)
			}
			res.Epoch = reconcile(cmd.Context(), f)
			recordReach(d, cfg, herr) // after the reconcile: it records another server at the address
			// After the reconcile, whose success clears f.Hold: an answering
			// server that is the one joined is asked whether its extraction
			// works; otherwise the recorded hold stands.
			if herr == nil && otherServer(d, cfg) == nil && f.StartedOver() == nil {
				res.Extraction = extractionGate(cmd.Context(), d, f.Client, cfg.Server.Bank, cfg.LLM.Provider, now())
			} else {
				res.Extraction = extractionHold(d, cfg.Server.Bank)
			}
			if f.Hold == "" {
				f.Hold = res.Extraction
			}
			rep, failed := reportFlush(flushHarnesses(cmd, f, groups, retain.Options{}, d))
			res.Sessions = rep.Counts
			// Every unsent session, from the transcripts: a flush that stops
			// at the first failure (server down, a hold) counts one.
			state.RecordWaiting(d, f.UnsentSessions(files))
			tags, terr := f.Client.Tags(cmd.Context(), cfg.Server.Bank, "project:")
			if terr != nil {
				tags = nil // not read: no project is taken for forgotten
			}
			res.Families = refreshFamilies(d, cfg, f.Resolver, tags)
			if n, err := dropSettled(d); err == nil && n > 0 {
				res.Backfill = fmt.Sprintf("%d queued session(s) had nothing left to send", n)
			}
			if st, err := state.Load(d.StateFile()); err == nil && st.Backfill != nil && len(st.Backfill.Sessions) > 0 && st.Backfill.Paused == "" && (f.Hold == "" || config.IsMistral5Model(cfg.LLM.Model)) {
				hold := previewQueueHold(d, cfg, st.Backfill.PreviewConsent, "backfill", "backsight retain backfill")
				switch {
				case hold != "":
					res.Backfill = hold
				case f.Hold != "":
					// Another reconcile hold keeps the queue untouched.
				case cfg.LLM.Provider == "claude-code" && !st.Backfill.AllowSubscription:
					// The subscription lane stays closed as before.
				default:
					prices := retain.PricesForLLM(cfg.LLM)
					if release, err := acquireBackfill(d); err != nil {
						res.Backfill = "skipped: another backfill is running"
					} else {
						br, berr := runBackfill(cmd.Context(), f, d, cfg, prices, true, nil)
						release()
						res.Backfill = fmt.Sprintf("%d/%d", br.Done, br.Total)
						if berr != nil {
							res.Backfill += " paused: " + br.Paused
						}
					}
				}
			}
			if (f.Hold == "" || config.IsMistral5Model(cfg.LLM.Model)) && otherServer(d, cfg) == nil {
				ir, ierr := filesImportInTick(cmd.Context(), f, d, cfg, tw)
				res.Import, res.importSent = ir.String(), ir.Sent
				if ierr != nil {
					res.Import = strings.TrimPrefix(res.Import+"; failed: "+redacted(ierr, sec).Error(), "; ")
				}
			}
			if otherServer(d, cfg) != nil {
				// Not the server this client joined: nothing is written to
				// it, notes stay queued (decision 0073).
				res.Notes.Kept, _ = notesOutboxFor(d, home, cfg).Pending()
				failed = &output.Error{Code: output.Partial, Message: "nothing sent: a different server answers at the joined address; run backsight doctor"}
			} else {
				ob := notesOutboxFor(d, home, cfg)
				ob.Gate = notesGate(d, cfg, f.StartedOver) // queued notes go to the server this tick began with only
				if res.Extraction != "" {
					// The notes wait too: sent now, each would fail on the server.
					res.Notes.Kept, _ = ob.Pending()
				} else {
					res.Notes, err = ob.Flush(cmd.Context(), f.Client, cfg.Server.Bank, f.MachineID)
					emitNoteEvents(d.State, res.Notes)
				}
				// No note queued asks no gate: the deletes below look again.
				if errors.Is(err, retain.ErrStartedOver) || errors.Is(f.StartedOver(), retain.ErrStartedOver) {
					// The client is the old server's: nothing is written or
					// deleted there any more, as during a mismatch.
					res.Notes.Kept, _ = ob.Pending()
					failed = &output.Error{Code: output.Partial, Message: "nothing sent: this PC's sends started over for another server (connect) since this tick began; the next tick sends"}
				} else {
					if err != nil || res.Notes.Kept > res.Notes.Held {
						failed = &output.Error{Code: output.Partial, Message: "some notes stay queued; the next tick retries them"}
					}
					// After the sends: a slow server delays this look, never them.
					res.Purges = guardTick(cmd.Context(), f, cfg)
					res.Pruned = pruneBriefings(cmd.Context(), cfg.Server.Bank, briefingFor(cfg), f.Client)
					res.BriefingTriggers = tickBriefingTriggers(cmd.Context(), d, cfg, f.Client, tw)
					if herr == nil {
						res.States = statesCheckInTick(cmd.Context(), d, cfg, f.Client, tw, ledger)
					}
				}
			}
			res.Index = refreshIndex(cmd.Context(), d, cfg.Server.Bank, f.Client)
			feedbackSteps() // after the sends: a slow server delays this look, never them
			res.History = importInTick(cmd.Context(), d, home, cfg, ledger.read)
			pruneSessions(d)
			if failed != nil {
				res.Status = "partial"
			}
			return finish(failed)
		},
	}
}

// recordReach records the tick's health call (state.Reach). An answer
// while another server holds the joined address is not this PC's server
// answering: only a failure is recorded then.
func recordReach(d paths.Dirs, cfg config.Config, herr error) {
	if herr == nil && otherServer(d, cfg) != nil {
		return
	}
	state.RecordReach(d, herr == nil, now())
}

// ensureSelfCheck: the first tick of a binary hashes it against its signed
// checksums.txt and records the result; later ticks read the record. A
// failure is doctor's to report: the tick goes on.
func ensureSelfCheck(d paths.Dirs) string {
	exe, err := selfExe()
	if err != nil {
		return selfcheck.Failed
	}
	rec, _ := selfcheck.Ensure(d, exe)
	return rec.Status
}

func tickText(r tickResult) string {
	metrics := ""
	if r.MetricsIndex != "" {
		metrics = ", metrics index " + r.MetricsIndex
	}
	if r.Status == "skipped" {
		// A tick skipped for components.write = false still shares.
		return "skipped: " + r.Reason + r.sharingText() + metrics + "\n"
	}
	msg := fmt.Sprintf("%s: sessions %v, notes sent %d, queued %d (%d ms)", r.Status, r.Sessions, r.Notes.Sent, r.Notes.Kept, r.MS)
	if r.Extraction != "" {
		msg += ", " + r.Extraction
	}
	if r.Backfill != "" {
		msg += ", backfill " + r.Backfill
	}
	if r.Import != "" {
		msg += ", import " + r.Import
	}
	if r.Epoch != "" {
		msg += ", " + r.Epoch
	}
	if r.Purges != "" {
		msg += ", " + r.Purges
	}
	if r.BriefingTriggers != "" {
		msg += ", " + r.BriefingTriggers
	}
	if r.States != "" {
		msg += ", " + r.States
	}
	if r.Server != "" {
		msg += ", " + r.Server
	}
	if r.Feedback.Rebuilt != "" {
		msg += ", feedback ledger database unreadable: set aside and rebuilt from the journal"
	}
	if r.Unhidden > 0 {
		msg += fmt.Sprintf(", %d hidden memory(ies) rewritten or gone, no longer marked hidden", r.Unhidden)
	}
	if r.History != "" {
		msg += ", " + r.History
	}
	return msg + r.sharingText() + metrics + "\n"
}

// sharingText is the tick line's parts for the sharing step (the shared
// counts, this PC's daily figures, the other PCs'), each after ", ".
func (r tickResult) sharingText() string {
	msg := ""
	if r.SharedUp {
		msg += ", this machine's counts sent to the server"
	}
	if r.SharedMachines > 0 {
		msg += fmt.Sprintf(", counts of %d other machine(s) in use", r.SharedMachines)
	}
	if r.SharedError != "" {
		msg += ", counts not shared (" + r.SharedError + "): the next tick retries"
	}
	if r.SharedSkipped > 0 {
		msg += fmt.Sprintf(", %d shared document(s) skipped (unreadable or of a newer version)", r.SharedSkipped)
	}
	if t := r.metricsText(); t != "" {
		msg += ", " + t
	}
	if t := r.fetchText(); t != "" {
		msg += ", " + t
	}
	return msg
}

// tickRead is the ledger as the tick's steps after the settle read it
// (tickLedger): ledgerReader's All, read at the first read and kept for
// the others until again, which a step that journaled calls, so that the
// next read sees what it journaled. The tick logs one fallback at most:
// once a read fell back, the reads after it log none.
type tickRead struct {
	d        paths.Dirs
	cfg      config.Config
	tw       *telemetry.Writer
	mu       sync.Mutex
	done     bool
	l        feedback.Ledger
	err      error
	fellBack bool
}

// tickLedger is the tick's read of the ledger, nothing read yet.
func tickLedger(d paths.Dirs, cfg config.Config, tw *telemetry.Writer) *tickRead {
	return &tickRead{d: d, cfg: cfg, tw: tw}
}

// read is the ledger, read at the first call and after again only. With
// feedback off it reads as an empty ledger.
func (t *tickRead) read() (feedback.Ledger, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return t.l, t.err
	}
	t.done = true
	r := ledgerReader(t.d, t.cfg, false, t.tw)
	if r == nil {
		t.l, t.err = feedback.Ledger{Schema: feedback.LedgerSchema, Memories: map[string]feedback.Entry{}}, nil
		return t.l, t.err
	}
	c := r.(ledgerChain)
	if t.fellBack {
		c.tw = nil
	}
	c.fellBack = &t.fellBack
	t.l, t.err = c.All()
	return t.l, t.err
}

// again makes the next read read the ledger again.
func (t *tickRead) again() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = false
}

// importTickBudget bounds a tick's import of earlier history, its local
// reading included (its server checks keep their importCheckBudget).
var importTickBudget = 60 * time.Second

// importTickContext bounds the import by importTickBudget; tests end it
// themselves, at a point of the import they choose.
var importTickContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, importTickBudget)
}

// importInTick imports earlier history, once the binary that brings it
// is installed: at each tick, within importTickBudget, until a run goes
// through every source (the ledger's HistoryImported). A run cut short
// keeps what it journaled, and the next tick goes on. Best effort: what
// it did, "" when there is nothing to do (feedback off, done already, the
// ledger unreadable) or another import is running.
func importInTick(ctx context.Context, d paths.Dirs, home string, cfg config.Config, ledger func() (feedback.Ledger, error)) string {
	if !cfg.Feedback.Enabled {
		return ""
	}
	if l, err := ledger(); err != nil || !l.HistoryImported.IsZero() {
		return ""
	}
	ctx, cancel := importTickContext(ctx)
	defer cancel()
	res, err := importHistory(ctx, d, home, time.Time{}, false, "jobs tick")
	shows, credits := res.totals()
	switch {
	case errors.As(err, new(importRunning)):
		return "" // the run in progress reports
	case err != nil:
		return "earlier history not imported (" + err.Error() + ")"
	case res.Waiting:
		return fmt.Sprintf("earlier history: %d shows and %d credits imported; marked complete once the server answers", shows, credits)
	case !res.Complete:
		return fmt.Sprintf("earlier history: %d shows and %d credits imported, the rest at the next tick", shows, credits)
	}
	return fmt.Sprintf("earlier history imported: %d shows and %d credits", shows, credits)
}

// sessionTTL: session state older than this is deleted (it holds prompt
// words and reply excerpts; a resumed session starts a fresh state).
const (
	sessionTTL = 30 * 24 * time.Hour
	pausedTTL  = 90 * 24 * time.Hour
)

func pruneSessions(d paths.Dirs) {
	(retain.Attributor{Dir: d.AttributionDir()}).PruneAttribution(now(), retain.AttributionKeep)
	session.PruneLive(d.SessionsDir(), 7*24*time.Hour, now())
	ents, err := os.ReadDir(d.SessionsDir())
	if err != nil {
		return
	}
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && !e.IsDir() && now().Sub(fi.ModTime()) > sessionTTL {
			id := strings.TrimSuffix(e.Name(), ".json")
			// A pause, or a paused stretch not flushed yet, outlives the
			// pruning, for pausedTTL: a session resumed weeks later stays
			// paused; one never resumed does not hold its excerpts forever.
			if st, err := (session.Store{Dir: d.SessionsDir()}).Load(id); err != nil || ((st.Paused || len(st.PausedSpans) > 0) && now().Sub(fi.ModTime()) < pausedTTL) {
				continue
			}
			_ = os.Remove(filepath.Join(d.SessionsDir(), e.Name()))
		}
	}
}

// briefingFor is the briefing the pages are kept for: none when the read
// side is off, so that its pages go; "model" while the A/B may serve a
// session one (recall.briefing_ab, decision 0100 §4).
func briefingFor(cfg config.Config) string {
	switch {
	case !cfg.Components.Read:
		return "recent"
	case cfg.Recall.BriefingPages():
		return "model"
	}
	return cfg.Recall.Briefing
}

// pruneBriefings deletes backsight's briefing pages (decision 0060) of
// projects with no memory in briefingIdleDays, and all of them when the
// briefing is "recent": the server would keep refreshing them for nothing.
// Other mental models are never touched. Best effort.
func pruneBriefings(ctx context.Context, bank, briefing string, cl *hindsight.Client) []string {
	models, err := cl.MentalModelsMetadata(ctx, bank) // every tick: no page content
	if err != nil {
		return nil
	}
	var pruned []string
	for _, m := range models {
		if !strings.HasPrefix(m.ID, briefingModelPrefix) {
			continue
		}
		idle := briefing != "model"
		if t, err := time.Parse(time.RFC3339Nano, m.LastRefreshedAt); !idle && (err != nil || now().Sub(t) < briefingIdleDays*24*time.Hour) {
			continue // new (first refresh pending) or refreshed lately: deleting would recreate it at the next session
		}
		if !idle {
			idle = true
			for _, t := range m.Tags {
				if mem, err := cl.Recent(ctx, bank, t, "", 1); err != nil || (len(mem) > 0 && now().Sub(mem[0].When()) < briefingIdleDays*24*time.Hour) {
					idle = false // active, or unknown: kept
				}
			}
		}
		if idle && cl.DeleteMentalModel(ctx, bank, m.ID) == nil {
			pruned = append(pruned, m.ID)
		}
	}
	return pruned
}

// refreshIndex rebuilds the entity index when it is older than a day; best
// effort, the hooks only read it.
func refreshIndex(ctx context.Context, d paths.Dirs, bank string, cl *hindsight.Client) string {
	if idx, err := recall.LoadIndex(d.EntitiesFile()); err == nil && !idx.Stale(now()) {
		return ""
	}
	idx, err := recall.BuildIndex(ctx, cl, bank, now())
	if err == nil {
		err = idx.Save(d.EntitiesFile())
	}
	if err != nil {
		return "failed: " + err.Error()
	}
	return "rebuilt"
}
