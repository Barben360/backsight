package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/metricsfile"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/release"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

// telemetryMonths: month files kept by the rotation, a year of stats and
// the month in progress.
const telemetryMonths = 13

type maintainResult struct {
	Status  string   `json:"status"` // done | skipped
	Reason  string   `json:"reason,omitempty"`
	Rotated []string `json:"telemetry_rotated,omitempty"`
	Doctor  string   `json:"doctor,omitempty"` // snapshot: N error(s), M warning(s)
	Backup  string   `json:"backup,omitempty"` // the archive written, or why none
	Update  string   `json:"update,omitempty"` // up to date | <v> available | failed: why
	// Reattribute: the free moves made after the backup, what is left to
	// send again, or why it did not run.
	Reattribute string `json:"reattribute,omitempty"`
	// Purges: the daily look at every purge tombstone for a document an
	// older client wrote again, "" when none was found.
	Purges string `json:"purges,omitempty"`
	// SubagentSweep: the sweep of the stored subagent reports under the
	// report gate (maintainSubagentSweep), "" when it had nothing to do.
	SubagentSweep string `json:"subagent_sweep,omitempty"`
	// Rename: the legacy bank's move to the new names, after the backup,
	// when an update could not finish it (pending operations).
	Rename string `json:"rename,omitempty"`
	// MetricsIndex: the pruning of the metrics index (maintainIndex).
	MetricsIndex string `json:"metrics_index,omitempty"`
	// FeedbackLedger: the side files of the feedback ledger removed
	// (maintainLedger), "" when there were none.
	FeedbackLedger string `json:"feedback_ledger,omitempty"`
	// RebuildPlans: the scratch folders of feedback rebuild plans that
	// died, removed or not (sweepRebuildPlans), "" when there were none.
	RebuildPlans string `json:"rebuild_plans,omitempty"`
	// MetricsRotated: the metrics month files removed past the months kept.
	MetricsRotated []string `json:"metrics_rotated,omitempty"`
	// DoctorHistory: "<n> check(s)" kept in the day's history line, or
	// "not written (<class>)".
	DoctorHistory string `json:"doctor_history,omitempty"`
	// ServerDaily: the server-daily step's line (collectServerDaily).
	ServerDaily string `json:"server_daily,omitempty"`
	// MemoryDocs: the memory-docs step's line (collectMemoryDocs).
	MemoryDocs string `json:"memory_docs,omitempty"`
	MS         int    `json:"ms"`

	// BriefingTriggers: the briefing pages given the refresh floor
	// (maintainBriefingTriggers), "" when all had it.
	BriefingTriggers string `json:"briefing_triggers,omitempty"`
}

// newJobsMaintainCmd is the daily job (decision 0025): telemetry rotation,
// a backup (when backup.enabled), the update check (and its apply with
// update.auto_apply) and a doctor snapshot.
// A failed update check (offline, rate limited) is recorded for doctor and
// never fails the job.
func newJobsMaintainCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "maintain",
		Short: "Daily upkeep: telemetry rotation, backup, update check, doctor snapshot",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			start := time.Now()
			d, home, err := machine()
			if err != nil {
				return err
			}
			tw := telemetry.New(d.State, telemetry.Common{BinaryVersion: buildinfo.Version})
			res := maintainResult{Status: "done"}
			plansFailed := false
			finish := func() error {
				res.MS = int(time.Since(start).Milliseconds())
				tw.Emit(telemetry.Job{Name: "maintain", Status: res.Status, MS: res.MS,
					Details: map[string]any{"rotated": len(res.Rotated), "doctor": res.Doctor, "backup": res.Backup, "reattribute": res.Reattribute, "purges": res.Purges, "update": res.Update, "reason": res.Reason}})
				var failed error
				if res.Status == "partial" {
					var why []string
					if strings.HasPrefix(res.Backup, "failed") {
						why = append(why, "the backup failed: "+res.Backup)
					}
					if plansFailed {
						why = append(why, "rebuild plans: "+res.RebuildPlans)
					}
					failed = &output.Error{Code: output.Partial, Message: strings.Join(why, "; ") + "; the next run retries"}
				}
				return e.report("jobs maintain", res, func() string { return maintainText(res) }, failed)
			}
			l, err := state.TryAcquire(filepath.Join(d.LocksDir(), "job-maintain.lock"), "jobs maintain")
			var held *state.HeldError
			switch {
			case errors.As(err, &held) && held.Stale && state.BreakStale(held) == nil:
				if l, err = state.TryAcquire(filepath.Join(d.LocksDir(), "job-maintain.lock"), "jobs maintain"); err != nil {
					res.Status, res.Reason = "skipped", "another maintain is running"
					return finish()
				}
			case err != nil:
				res.Status, res.Reason = "skipped", "another maintain is running"
				return finish()
			}
			defer func() { _ = l.Release() }()
			if state.MaintenanceHeld(d.MaintenanceLock()) {
				res.Status, res.Reason = "skipped", "maintenance in progress"
				return finish()
			}
			res.Rotated = rotateTelemetry(d.TelemetryDir(), now(), telemetryMonths)
			res.MetricsRotated = metricsfile.Rotate(d.MetricsDir(), now(), metricsfile.KeepMonths)
			res.MetricsIndex = maintainIndex(cmd.Context(), d, home)
			res.FeedbackLedger = maintainLedger(cmd.Context(), d, home)
			if res.RebuildPlans, plansFailed = sweepRebuildPlans(d, now()); plansFailed {
				res.Status = "partial"
			}
			archive, noBackup := "", "backup.enabled is off, and the moves wait for a backup"
			if cfg, _, err := loadServerConfig(); err == nil && cfg.Backup.Enabled {
				// The maintenance lock above is checked, not held: backup
				// create takes it for the dump itself.
				if b, err := createBackup(cmd.Context(), nil); err != nil {
					res.Status, res.Backup = "partial", "failed: "+err.Error()
					noBackup = "today's backup failed"
				} else {
					res.Backup = b.Path
					archive = b.Path
					if b.Skipped != "" {
						res.Backup, archive = "skipped: "+b.Skipped, ""
						noBackup = "the server is remote, so no backup is taken here: run backsight retain reattribute after backing it up on its host"
					}
				}
			}
			// The pages get their floor before any step that makes the
			// server consolidate (moves, purges, the sweep), which refreshes
			// them, and before an update applied replaces this binary.
			res.BriefingTriggers = maintainBriefingTriggers(cmd.Context(), d, tw)
			var moved int
			res.Reattribute, moved = maintainReattribute(cmd.Context(), d, archive, noBackup)
			res.Purges = guardMaintain(cmd.Context(), d, home)
			res.SubagentSweep = maintainSubagentSweep(cmd.Context(), d, tw, strings.HasPrefix(res.Backup, "failed"))
			if archive != "" {
				res.Rename = maintainRename(cmd.Context(), d)
			}
			res.Update = maintainUpdate(cmd.Context(), d)
			// This run counts as maintain running: the snapshot must not
			// find maintain late after a weekend off.
			tw.Emit(telemetry.Job{Name: "maintain", Status: "started"})
			denv := doctorEnv(d, home)
			rep := doctorRun(cmd.Context(), denv)
			// Not on a day the server consolidates moved memories again: the
			// reading would be taken mid-way, and serve as next week's base.
			if moved == 0 && serverSettled(cmd.Context()) {
				recordNoise(d, rep)
			}
			res.Doctor = fmt.Sprintf("%d error(s), %d warning(s)", rep.Errors, rep.Warnings)
			snapshot := map[string]any{"generated_at": now().UTC(), "binary_version": buildinfo.Version, "report": rep}
			if raw, err := json.MarshalIndent(snapshot, "", "  "); err == nil {
				_ = fsutil.WriteAtomic(filepath.Join(d.State, "doctor-snapshot.json"), raw, 0o600)
			}
			res.DoctorHistory = maintainDoctorHistory(d, rep, now)
			// The day's transcript count, doctor's retention-sweep baseline
			// (decision 0099 §5): file dates only, never their contents.
			_ = doctor.RecordTranscripts(d.State, denv.WiredLocation(), denv.ManagedDir, now())
			res.ServerDaily = maintainServerDaily(cmd.Context(), d, now)
			res.MemoryDocs = maintainMemoryDocs(cmd.Context(), d, home, now)
			maintainConfig(tw, now, localZone())
			return finish()
		},
	}
}

// maintainDoctorHistory keeps this run's check ids and statuses (nothing
// else) as one doctor-history line. Interactive doctor runs are not kept.
// A write failure is the returned text, never an error.
func maintainDoctorHistory(d paths.Dirs, rep doctor.Report, clock func() time.Time) string {
	checks := make(map[string]string, len(rep.Checks))
	for _, c := range rep.Checks {
		checks[c.ID] = string(c.Status)
	}
	w := metricsfile.New(d.MetricsDir(), buildinfo.Version)
	w.Now = clock
	if err := w.Append(metricsfile.DoctorRun{Checks: checks}); err != nil {
		return "not written (" + writeClass(err) + ")"
	}
	return fmt.Sprintf("%d check(s)", len(checks))
}

// localZone is the zone of the local dates maintain keeps; tests swap it
// rather than write time.Local, which other goroutines read (issue #204).
var localZone = func() *time.Location { return time.Local }

// maintainConfig emits the numeric settings as a config event unless the
// telemetry month files (the current and the previous) already hold one of
// today's date in local with the same hash: once a day, and again the same
// day when a setting changed.
func maintainConfig(tw *telemetry.Writer, clock func() time.Time, local *time.Location) {
	cfg, _, err := loadServerConfig()
	if err != nil {
		return
	}
	vals := config.NumericSettings(cfg)
	sum := config.SettingsSHA256(vals)
	at := clock()
	dir := tw.Dir()
	var lastTS time.Time
	var lastSum string
	for _, m := range []time.Time{at.UTC().AddDate(0, -1, 0), at.UTC()} {
		raw, err := fsutil.ReadFileShared(filepath.Join(dir, "events-"+m.Format("2006-01")+".jsonl"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, `"config"`) {
				continue
			}
			var ev struct {
				Event  string `json:"event"`
				TS     string `json:"ts"`
				SHA256 string `json:"sha256"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil || ev.Event != "config" {
				continue
			}
			if ts, err := time.Parse(time.RFC3339Nano, ev.TS); err == nil && !ts.Before(lastTS) {
				lastTS, lastSum = ts, ev.SHA256
			}
		}
	}
	day := func(t time.Time) string { return t.In(local).Format("2006-01-02") }
	if !lastTS.IsZero() && day(lastTS) == day(at) && lastSum == sum {
		return
	}
	tw.WithClock(clock).Emit(telemetry.Config{SHA256: sum, Values: vals})
}

// maintainUpdate runs the update check against the configured source and
// records it; with update.auto_apply (off by default, SPEC §11.7) it then
// applies the newest release, or resumes an unfinished update to this
// binary. Its outcome is one line for the job's report; a failed or rolled
// back apply never fails the job (doctor keeps showing the update). A
// release whose apply failed past its install is recorded and skipped
// until a newer one appears or the user runs update apply: each try costs
// a safety backup and a rollback.
func maintainUpdate(ctx context.Context, d paths.Dirs) string {
	_, cfg, err := updateConfig()
	if err != nil {
		return "failed: " + err.Error()
	}
	if m, err := state.ReadUpdateMarker(d); cfg.Update.AutoApply && err == nil && m != nil && m.To == buildinfo.Version {
		return autoApply(ctx, d, m.To)
	}
	cctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	res, err := checkUpdates(cctx, releaseSource(cfg, ""), buildinfo.Version, cfg.Update.Prereleases)
	cancel()
	recordUpdateCheck(d, res, err)
	switch {
	case err != nil:
		return "failed: " + err.Error()
	case !res.UpdateAvailable:
		return "up to date"
	case !cfg.Update.AutoApply:
		return res.Latest + " available"
	}
	if st, err := state.Load(d.StateFile()); err == nil && st.AutoApply != nil && !release.NewerThan(res.Latest, st.AutoApply.Failed) {
		f := st.AutoApply
		return fmt.Sprintf("%s available, auto-apply skipped: %s failed on %s (exit %d); run backsight update apply", res.Latest, f.Failed, f.At.UTC().Format("2006-01-02"), f.Code)
	}
	return autoApply(ctx, d, res.Latest)
}

// autoApply runs update apply for jobs maintain and records a failure
// past the install (a resumable exit 40 is not one).
func autoApply(ctx context.Context, d paths.Dirs, latest string) string {
	ar := updateApplyResult{Installed: buildinfo.Version, Steps: []step{}, Migrations: []string{}}
	err := runUpdateApply(ctx, &ar, updateApplyFlags{auto: true}, func(string, string, string) {})
	code := output.CodeOf(err)
	switch {
	case err == nil && ar.UpToDate:
		return "up to date"
	case err == nil:
		if st, lerr := state.Load(d.StateFile()); lerr == nil && st.AutoApply != nil {
			_ = state.UpdateWithin(d, "jobs maintain", recordWait, func(s *state.State) error { s.AutoApply = nil; return nil })
		}
		return "applied " + ar.Target
	case ar.changed && code != output.Partial:
		_ = state.UpdateWithin(d, "jobs maintain", recordWait, func(s *state.State) error {
			s.AutoApply = &state.AutoApply{Failed: ar.Target, Code: code, Error: err.Error(), At: now().UTC().Truncate(time.Second)}
			return nil
		})
	}
	return latest + " available, auto-apply failed (exit " + fmt.Sprint(code) + "): " + err.Error()
}

// rotateTelemetry removes month files older than keep months (the current
// month counts as one).
func rotateTelemetry(dir string, at time.Time, keep int) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	oldest := time.Date(at.UTC().Year(), at.UTC().Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -(keep - 1), 0).Format("2006-01")
	var removed []string
	for _, e := range ents {
		month, ok := strings.CutPrefix(strings.TrimSuffix(e.Name(), ".jsonl"), "events-")
		if !ok || e.IsDir() || len(month) != 7 || month >= oldest {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			removed = append(removed, e.Name())
		}
	}
	return removed
}

func maintainText(r maintainResult) string {
	if r.Status == "skipped" {
		return "skipped: " + r.Reason + "\n"
	}
	purges := ""
	if r.Purges != "" {
		purges = ", " + r.Purges
	}
	if r.SubagentSweep != "" {
		purges += ", " + r.SubagentSweep
	}
	if r.Rename != "" {
		purges += ", bank rename " + r.Rename
	}
	metrics := ""
	if r.MetricsIndex != "" {
		metrics = ", metrics index " + r.MetricsIndex
	}
	if r.FeedbackLedger != "" {
		metrics += ", feedback ledger " + r.FeedbackLedger
	}
	if r.RebuildPlans != "" {
		metrics += ", rebuild plans " + r.RebuildPlans
	}
	history := ""
	switch {
	case strings.HasPrefix(r.DoctorHistory, "not written"):
		history = ", doctor history: " + r.DoctorHistory
	case r.DoctorHistory != "":
		history = ", doctor history " + r.DoctorHistory
	}
	if r.ServerDaily != "" {
		history += ", " + r.ServerDaily
	}
	if r.MemoryDocs != "" {
		history += ", " + r.MemoryDocs
	}
	if r.BriefingTriggers != "" {
		history += ", " + r.BriefingTriggers
	}
	return fmt.Sprintf("%s: %d telemetry file(s) rotated%s, backup %s, re-attribution %s%s, update %s, doctor %s%s (%d ms)\n", r.Status, len(r.Rotated), metrics,
		map[bool]string{true: "off", false: r.Backup}[r.Backup == ""], r.Reattribute, purges, r.Update, r.Doctor, history, r.MS)
}

// maintainReattribute applies the moves in place of retain reattribute
// after the daily backup, once that backup is verified, and never sends
// anything again (that costs extraction: the user answers it, doctor
// shows it). archive is today's backup, "" when there is none (noBackup
// says why). When it does not run, the reason is recorded for doctor.
// moved is how many documents it moved.
func maintainReattribute(ctx context.Context, d paths.Dirs, archive, noBackup string) (string, int) {
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return "failed: " + err.Error(), 0
	}
	skip := func(why string) (string, int) {
		st, _, _ := retain.LoadReattributionStatus(d.State)
		st.Skipped, st.SkippedAt = why, now().UTC()
		_ = retain.SaveReattributionStatus(d.State, st)
		return "skipped: " + why, 0
	}
	switch {
	case !cfg.Components.Write:
		return skip(writeOffReason)
	case cfg.LLM.Provider == "claude-code":
		return skip("the claude-code provider would run the server's work after the moves on your subscription: run backsight retain reattribute --allow-subscription")
	case config.IsMistral5Model(cfg.LLM.Model):
		return skip("the Mistral Public Preview model would consolidate the moves again: run backsight retain reattribute --allow-preview")
	case archive == "":
		return skip(noBackup)
	}
	// Nothing to move: no verification (a throwaway restore) needed; the
	// run still judges and records what is left.
	if p, perr := runReattribute(ctx, reattributeFlags{plan: true}, reattributeOptions{backedUp: true, freeOnly: true}); perr == nil && len(p.Plan.Retags) == 0 {
		r, err := runReattribute(ctx, reattributeFlags{}, reattributeOptions{backedUp: true, freeOnly: true})
		if err != nil {
			return "failed: " + err.Error(), 0
		}
		out := "0 moved"
		if n := len(r.Plan.Resends); n > 0 {
			out += fmt.Sprintf(", %d session(s) to send again (%s): backsight retain reattribute --plan", n, estimateText(r.Plan.Cost))
		}
		return out, 0
	} else if fe := (*foldsRecordError)(nil); errors.As(perr, &fe) {
		return skip(fe.Error()) // no backup verified for a run that would stop there
	}
	_, _, ids, err := backupKeys(d, cfg, sec, false)
	if err == nil {
		var v backupVerifyResult
		if v, err = verifyArchive(ctx, d, cfg, ids, archive); err == nil && !v.OK {
			err = fmt.Errorf("its counts differ from its manifest")
		}
	}
	if err != nil {
		return skip("today's backup did not verify (" + err.Error() + ")")
	}
	r, err := runReattribute(ctx, reattributeFlags{}, reattributeOptions{backedUp: true, freeOnly: true})
	if err != nil {
		return "failed: " + err.Error(), len(r.Retagged)
	}
	out := fmt.Sprintf("%d moved", len(r.Retagged))
	if r.Deferred > 0 {
		out += fmt.Sprintf(" (%d more on the next days)", r.Deferred)
	}
	if n := len(r.Plan.Resends); n > 0 {
		out += fmt.Sprintf(", %d session(s) to send again (%s): backsight retain reattribute --plan", n, estimateText(r.Plan.Cost))
	}
	return out, len(r.Retagged)
}

// writeOffReason: another integration writes; nothing of backsight's to
// keep in line.
const writeOffReason = "components.write is off"

// serverSettled: the server has no operation queued (a consolidation
// running would move the noise reading).
func serverSettled(ctx context.Context) bool {
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return false
	}
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 10*time.Second)
	if err != nil {
		return false
	}
	n, err := cl.QueuedOperations(ctx, cfg.Server.Bank)
	return err == nil && n == 0
}

// recordNoise keeps today's reading of the transverse pool's noise from
// the doctor snapshot, so doctor can tell when it grows.
func recordNoise(d paths.Dirs, rep doctor.Report) {
	for _, c := range rep.Checks {
		if c.ID == "noise-transverse" && c.Measure != nil && c.Measure["total"] > 0 {
			_ = retain.RecordNoise(d.State, retain.NoisePoint{At: now().UTC(), Named: int(c.Measure["named"]), Total: int(c.Measure["total"])})
		}
	}
}

// maintainRename moves a legacy bank to the new names, right after a
// backup: update apply leaves it here when the server was busy. "" when
// there is nothing to rename.
func maintainRename(ctx context.Context, d paths.Dirs) string {
	cfg, sec, err := loadServerConfig()
	if err != nil || cfg.Server.Mode != "local" || cfg.Server.Bank != config.LegacyBank {
		return ""
	}
	r, err := runBankRename(ctx, d, cfg, sec, false, renameWaitDaily)
	if err != nil {
		return "failed: " + redacted(err, sec).Error()
	}
	return r.From + " → " + r.To
}

// rebuildPlanTTL: a feedback rebuild --plan scratch folder this old was
// left by a plan that died (a plan takes seconds).
const rebuildPlanTTL = 24 * time.Hour

// sweepRebuildPlans removes the <state>/staging/rebuild-plan-* folders
// older than rebuildPlanTTL at now (a plan that died left its copy of the
// journal there), each entry through fsutil.RemoveRetry, and nothing else
// of staging: what it removed and could not ("" when there were none),
// failed when a removal failed.
func sweepRebuildPlans(d paths.Dirs, now time.Time) (line string, failed bool) {
	staging := filepath.Join(d.State, "staging")
	ents, err := os.ReadDir(staging)
	if err != nil {
		return "", false
	}
	var removed, kept []string
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "rebuild-plan-") {
			continue
		}
		if fi, err := e.Info(); err != nil || now.Sub(fi.ModTime()) < rebuildPlanTTL {
			continue
		}
		if err := removeTree(filepath.Join(staging, e.Name())); err != nil {
			kept = append(kept, e.Name())
			continue
		}
		removed = append(removed, e.Name())
	}
	var out []string
	if len(removed) > 0 {
		out = append(out, "removed "+strings.Join(removed, ", "))
	}
	if len(kept) > 0 {
		out = append(out, "could not remove "+strings.Join(kept, ", "))
	}
	return strings.Join(out, ", "), len(kept) > 0
}
