package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/claudecfg"
	"github.com/Barben360/backsight/internal/claudecode"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/machines"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/scheduler"
	"github.com/Barben360/backsight/internal/selfcheck"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/shellword"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/termstyle"
)

type uninstallFlags struct {
	plan, stop, deleteData, purgeLocal, nonInteractive bool
	answers                                            []string
	answersFile                                        string
}

// retentionOffer is the cleanupPeriodDays backsight raised, offered back
// (decision 0041). Values are JSON ("null": the key was absent).
type retentionOffer struct {
	Settings string `json:"settings"`
	Before   string `json:"before"`
	Current  string `json:"current"`
	// Action: kept | restore (planned) | restored | changed_since (the
	// value is no longer the one backsight wrote: the user's, kept).
	Action string `json:"action"`
}

type uninstallResult struct {
	Plan      bool            `json:"plan"`
	Server    string          `json:"server"` // keep | stop | delete-data
	Steps     []undoAction    `json:"steps"`
	Retention *retentionOffer `json:"retention,omitempty"`
	Kept      []string        `json:"kept"`
	Warnings  []string        `json:"warnings,omitempty"`
	NextSteps []string        `json:"next_steps,omitempty"`
	// Trash: the files Windows would not delete because a program held
	// them (Claude Code sessions run the shim), moved to <data>\trash for
	// the cleaner (Windows only).
	Trash []string `json:"trash,omitempty"`
}

func newUninstallCmd(e *env) *cobra.Command {
	var f uninstallFlags
	cmd := &cobra.Command{
		Use:   "uninstall [--plan] [--stop | --delete-data] [--purge-local]",
		Short: "Remove backsight from this machine: plugin, permission rule, scheduler entries, shim and binaries",
		Long: "Removes the plugin and its marketplace, the permission rule, the scheduler entries, the shim, the command on PATH and the binaries; " +
			"offers back the transcript retention backsight raised. Config, secrets and state stay unless --purge-local. " +
			"The server stays (default), stops with --stop, or is deleted with its memories with --delete-data, which needs the bank id typed " +
			"(or --answer confirm_bank=<id>). Backups are never deleted.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := runUninstall(cmd.Context(), e, f)
			return e.report("uninstall", res, func() string { return uninstallText(termstyle.StyleOf(e.stdout), res) }, err)
		},
	}
	cmd.Flags().BoolVar(&f.plan, "plan", false, "list what would be removed and kept, changing nothing")
	cmd.Flags().BoolVar(&f.stop, "stop", false, "also stop the local server (its data is kept)")
	cmd.Flags().BoolVar(&f.deleteData, "delete-data", false, "also delete the local server and every memory in its bank (asks for the bank id)")
	cmd.Flags().BoolVar(&f.purgeLocal, "purge-local", false, "also delete config.toml, secrets.toml and the state directory (backups stay)")
	cmd.Flags().BoolVar(&f.nonInteractive, "non-interactive", false, "never prompt: exit 10 when an answer is needed")
	cmd.Flags().StringArrayVar(&f.answers, "answer", nil, "answer a question: confirm_bank=<id>, retention=keep|restore, identity_saved=yes, pre_images_ack=yes, drop_queued=yes")
	cmd.Flags().StringVar(&f.answersFile, "answers-file", "", "read answers from a file (id=value lines or a JSON object)")
	return cmd
}

// resume is the command that continues this run, every flag kept.
func (f uninstallFlags) resume() string {
	cmd := "backsight uninstall"
	for _, fl := range []struct {
		on   bool
		name string
	}{{f.stop, "--stop"}, {f.deleteData, "--delete-data"}, {f.purgeLocal, "--purge-local"}, {f.nonInteractive, "--non-interactive"}} {
		if fl.on {
			cmd += " " + fl.name
		}
	}
	if f.answersFile != "" {
		cmd += " --answers-file " + resumeWord(f.answersFile)
	}
	for _, a := range f.answers {
		cmd += " --answer " + resumeWord(a)
	}
	return cmd
}

// shellWord quotes s for a POSIX shell when it is not one plain word.
func shellWord(s string) string { return shellword.POSIX(s) }

// jobLockWait bounds the wait for a running jobs tick or jobs maintain.
var jobLockWait = 2 * time.Minute

// jobLockWaitHook runs each time a job's lock was found held and uninstall
// waits to try again; tests release the lock there.
var jobLockWaitHook = func() {}

// uninstallShareBudget bounds the deletes of this machine's shared counts and
// daily figures together.
var uninstallShareBudget = 5 * time.Second

// uninstallShareContext is the deletes' shared budget; tests end it
// themselves, once a delete reached the server.
var uninstallShareContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, uninstallShareBudget)
}

// The Windows seams; tests replace them (TestMain refuses both).
var (
	// deleteTaskFolder deletes Task Scheduler's empty folder \<project>,
	// which schtasks /Delete leaves behind.
	deleteTaskFolder = scheduler.DeleteTaskFolder
	// startCleaner starts the detached cleaner of the trash directory.
	startCleaner = startTrashCleaner
)

// The Windows cleaner's loop: cleanerTries attempts, cleanerPings-1
// seconds apart (ping -n N waits N-1 s): 60 × 5 s, five minutes. Tests
// shorten it.
var cleanerTries, cleanerPings = 60, 6

var uninstallAnswers = map[string][]string{"confirm_bank": nil, "retention": {"keep", "restore"}, "identity_saved": {"yes"},
	"pre_images_ack": {"yes"}, "drop_queued": {"yes"}}

func runUninstall(ctx context.Context, e *env, f uninstallFlags) (uninstallResult, error) {
	res := uninstallResult{Plan: f.plan, Server: "keep", Steps: []undoAction{}, Kept: []string{}}
	switch {
	case f.stop && f.deleteData:
		return res, &output.Error{Code: output.Usage, Message: "--stop and --delete-data exclude each other"}
	case f.stop:
		res.Server = "stop"
	case f.deleteData:
		res.Server = "delete-data"
	}
	answers, err := parseAnswers(f.answers, f.answersFile)
	if err != nil {
		return res, err
	}
	for k, v := range answers {
		allowed, known := uninstallAnswers[k]
		if !known {
			return res, &output.Error{Code: output.Usage, Message: "unknown answer " + k + ": uninstall asks confirm_bank, retention, identity_saved, pre_images_ack and drop_queued"}
		}
		if allowed != nil && !slices.Contains(allowed, v) {
			return res, &output.Error{Code: output.Usage, Message: fmt.Sprintf("answer %s=%s: want %s", k, v, strings.Join(allowed, " or "))}
		}
	}
	d, home, err := machine()
	if err != nil {
		return res, err
	}
	// Never in the middle of a restore, an update or a backup: the way
	// back from each needs the binary and its state (§11.4, 0067).
	if err := refuseWhileBusy(d); err != nil {
		return res, err
	}
	if state.UpdateIncomplete(d) {
		return res, &output.Error{Code: output.Blocked, Message: "an update did not finish (" + d.UpdateMarker() + "): run backsight doctor for the way back"}
	}
	generation := sendsGeneration(d) // before the config it goes with
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if errors.Is(err, fs.ErrNotExist) {
		cfg, err = config.Default(d, home), nil
	}
	sendsConfigLoaded()
	if err != nil {
		return res, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	if cfg.Server.Mode != "local" && (f.stop || f.deleteData) {
		return res, &output.Error{Code: output.Blocked, Message: "this PC is a client of the server at " + cfg.Server.URL + ": run backsight uninstall " + res.flag() + " on that server's host"}
	}
	st, err := state.Load(d.StateFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, blocked(err)
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return res, blocked(err)
	}
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return res, blocked(err)
	}
	backups := cfg.Backup.Dir
	if backups == "" {
		backups = filepath.Join(d.Data, "backups")
	}
	// Archives are kept wherever they are: the configured directory and
	// the default one, which holds those made before backup.dir changed.
	keep := []string{backups, filepath.Join(d.Data, "backups")}
	deployed := ""
	if cfg.Server.Mode == "local" {
		if deployed, err = runtimeFor(cfg).Deployed(); err != nil {
			return res, blocked(err)
		}
	}
	// On native even a kept server is stopped (nativeKept): it needs the
	// server lock as a stop does.
	stops := res.Server != "keep" || (cfg.Server.Mode == "local" && cfg.RuntimeKind() == "native")
	profiles := wiredProfiles(home, st, rec)
	offer := retentionOfferFor(home, st, rec, cfg)
	retired := 0
	if rec != nil {
		retired = retiredRuns(d, rec)
	}
	queued := queuedWrites(d)
	interactive := !e.json && !f.nonInteractive && !f.plan && stdinIsTerminal() && stdoutIsTerminal()

	// Every answer before any change.
	if !f.plan {
		var missing []setup.Question
		var actions []output.Action
		if f.deleteData && deployed != "" {
			got, ok := answers["confirm_bank"]
			if !ok && interactive {
				fmt.Fprintf(e.stdout, "\nThis deletes the memory server and every memory in bank %s. Backups are kept.\nType the bank id (%s) to confirm: ", cfg.Server.Bank, cfg.Server.Bank)
				if got, err = readLine(); err != nil {
					return res, blocked(err)
				}
				ok = true
			}
			switch {
			case !ok:
				missing = append(missing, setup.Question{ID: "confirm_bank", Required: true, Free: true,
					Prompt: "--delete-data deletes the memory server and every memory in bank " + cfg.Server.Bank + " (backups are kept): type the bank id to confirm"})
			case got != cfg.Server.Bank:
				return res, &output.Error{Code: output.Usage, Message: fmt.Sprintf("the bank id %q is not this server's (%s): nothing was changed", got, cfg.Server.Bank)}
			}
		}
		if offer != nil && offer.Action == "kept" {
			choice, ok := answers["retention"]
			if !ok && interactive {
				q := setup.Question{ID: "retention", Default: "keep", Recommended: "keep",
					Prompt: fmt.Sprintf("backsight raised Claude Code's transcript retention (cleanupPeriodDays) from %s to %s.", showJSON(offer.Before), offer.Current),
					Options: []setup.Option{{Value: "keep", Label: "keep " + offer.Current + " days: transcripts stay available for a later reinstall or backfill"},
						{Value: "restore", Label: "put back " + showJSON(offer.Before), Caveat: "Claude Code then deletes the transcripts older than that"}}}
				if choice, err = ask(e, q); err != nil {
					return res, err
				}
				if !slices.Contains(uninstallAnswers["retention"], choice) {
					return res, &output.Error{Code: output.Usage, Message: "retention: want keep or restore: nothing was changed"}
				}
			}
			if choice == "restore" {
				offer.Action = "restore"
			}
		}
		// --purge-local deletes the state and secrets: what only they hold
		// is asked for first (0067 block 3 review rules).
		purgeAsk := func(id, prompt, saved string, act output.Action) {
			if !f.purgeLocal || answers[id] == "yes" {
				return
			}
			if interactive && confirm(e, "\n"+prompt+"\n"+saved+" [y/N] ") {
				return
			}
			missing = append(missing, setup.Question{ID: id, Required: true, Prompt: prompt + ": answer yes once done",
				Options: []setup.Option{{Value: "yes", Label: saved}}})
			actions = append(actions, act)
		}
		if sec.BackupIdentity != "" {
			// Whatever backup.recipient says: archives made before it was set
			// open only with this identity.
			purgeAsk("identity_saved", "--purge-local deletes secrets.toml and the backup identity it holds, the only key to the backups made with it",
				"the backup identity is saved outside this machine",
				output.Action{Kind: "run_as_user", Cmd: "backsight backup identity show", Why: "print the backup identity to keep it somewhere safe: without it the backups cannot be restored"})
		}
		if retired > 0 {
			purgeAsk("pre_images_ack", "--purge-local deletes the backup copies setup kept when it retired an older Hindsight install, the only way to put its hooks and MCP servers back (backsight setup --undo)",
				"the older Hindsight install is not wanted back, or setup --undo already ran",
				output.Action{Kind: "run_as_user", Cmd: "backsight setup --undo", Why: "put the older Hindsight install's pieces back before their backup copies go"})
		}
		if queued.total() > 0 {
			purgeAsk("drop_queued", "--purge-local deletes "+queued.String()+", never sent to the server",
				"they can be dropped",
				output.Action{Kind: "run_as_user", Cmd: "backsight jobs tick", Why: "send the queued notes while the server answers; quarantined ones need backsight retain retry-quarantine"})
		}
		if len(missing) > 0 {
			var ids []string
			for _, q := range missing {
				ids = append(ids, q.ID)
			}
			return res, &output.Error{Code: output.NeedsUser, Questions: missing, Actions: actions, Resume: f.resume() + " --answer id=value",
				Message: "uninstall needs answers to " + strings.Join(ids, ", ") + " (--answer id=value): nothing was changed"}
		}
	} else if offer != nil && offer.Action == "kept" && answers["retention"] == "restore" {
		offer.Action = "restore"
	}
	res.Retention = offer

	// What exists before uninstall's own locks create the state directory.
	var local []string
	for _, dir := range []string{d.Config, d.State} {
		if _, err := os.Stat(dir); err == nil {
			local = append(local, dir)
		}
	}
	// The locks, in the state directory: setup's, then the jobs' (a running
	// tick or maintain finishes first, and none starts until the end), then
	// the server's when it is stopped or deleted. Released before
	// --purge-local deletes their directory.
	var held []func()
	releaseLocks := func() {
		for i := len(held) - 1; i >= 0; i-- {
			held[i]()
		}
		held = nil
	}
	defer releaseLocks()
	if !f.plan {
		unlock, err := setupLock(d, "uninstall")
		if err != nil {
			return res, err
		}
		held = append(held, unlock)
		unlocks, err := waitForJobs(ctx, d, func(msg string) {
			if !e.json {
				fmt.Fprintln(e.stderr, msg)
			}
		})
		held = append(held, unlocks...)
		if err != nil {
			releaseLocks()
			cleanLocks(d, local)
			return res, err
		}
		if stops && deployed != "" {
			unlock, err := serverLock(d, "uninstall")
			if err != nil {
				releaseLocks()
				cleanLocks(d, local)
				return res, err
			}
			held = append(held, unlock)
			// Another install's server is never stopped or deleted, and
			// nothing else goes either (issue #144).
			if err := ownProject(ctx, runtimeFor(cfg)); err != nil {
				releaseLocks()
				cleanLocks(d, local)
				return res, err
			}
		}
	} else {
		for _, name := range jobLocks {
			if h := state.Inspect(filepath.Join(d.LocksDir(), name+".lock")); h != nil && !h.Stale {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s is running (pid %d): uninstall waits up to %s for it to finish", h.Owner.Command, h.Owner.PID, jobLockWait))
			}
		}
	}
	// Windows: what a program holds cannot be deleted, but can be renamed
	// into the data root's trash, which a cleaner empties once released.
	var trash *trashBin
	if runtime.GOOS == "windows" && !f.plan {
		trash = &trashBin{dir: filepath.Join(d.Data, "trash")}
	}
	add := func(a undoAction) { res.Steps = append(res.Steps, a) }
	fail := func(name string, err error) (uninstallResult, error) {
		add(undoAction{Name: name, Status: "failed", Detail: errMessage(err)})
		var foreign harness.ForeignPluginError
		if errors.As(err, &foreign) {
			// No rerun can finish while the directory is not backsight's:
			// say what unblocks instead of offering one (review round 1,
			// MINOR 2).
			return res, &output.Error{Code: output.Partial, Message: name + ": " + errMessage(err) + "; remove that directory by hand, then rerun"}
		}
		return res, &output.Error{Code: output.Partial, Message: name + ": " + errMessage(err) + " (rerun to finish)", Resume: f.resume()}
	}
	saveRecord := func(change func(u *setup.Undo)) {
		if rec != nil && !f.plan {
			change(&rec.Undo)
			_ = rec.Save(d.SetupFile())
		}
	}

	// 1. The scheduler entries first: no job runs while the rest goes.
	if a, err := uninstallScheduler(ctx, f.plan, st); err != nil {
		return fail("scheduler", err)
	} else {
		add(a)
		saveRecord(func(u *setup.Undo) { u.Scheduler = false })
	}

	// 2. The plugin and its marketplace, in each profile backsight wired.
	if len(profiles) == 0 {
		add(undoAction{Name: "client", Status: "skipped", Detail: "no Claude Code profile is wired"})
	}
	for _, prof := range profiles {
		name := "client " + prof
		there, err := claudeCode.Installed(ctx, harnessEnv(claudeCode, home, prof))
		switch {
		case errors.Is(err, errClaudeMissing):
			add(undoAction{Name: name, Status: "skipped", Detail: "the claude command was not found"})
			res.Warnings = append(res.Warnings, "claude was not found: remove the plugin by hand once it is back (claude plugin uninstall "+plugin.PluginID()+"; claude plugin marketplace remove "+plugin.Marketplace+")")
			continue
		case err != nil:
			return fail(name, err)
		case !there:
			add(undoAction{Name: name, Status: "skipped", Detail: "plugin not installed there"})
			continue
		}
		detail := "plugin " + plugin.PluginID() + " and its marketplace removed"
		if !f.plan {
			restored, err := removePlugin(ctx, d, home, prof, "uninstall")
			if err != nil {
				return fail(name, err)
			}
			if restored {
				detail += "; " + restoredNote(home)
			}
		}
		add(undoAction{Name: name, Status: done(f.plan), Detail: detail})
	}

	// 3. Claude Code's settings, through the config editor (0042): the
	// permission rule, and the retention when the user takes it back.
	var edits []claudecfg.Edit
	for _, prof := range profiles {
		settings := claudecode.Locate(home, profileGetenv(home, prof)).Settings
		if _, err := os.Stat(settings); err != nil {
			continue
		}
		edits = append(edits, claudecfg.Edit{Target: settings, Apply: removeRules})
	}
	if offer != nil && offer.Action == "restore" {
		pre := []byte(`{"cleanupPeriodDays":` + offer.Before + `}`)
		if offer.Before == "null" {
			pre = []byte(`{}`) // absent before: removed again
		}
		edits = append(edits, claudecfg.Edit{Target: offer.Settings, Apply: restoreKey(pre, "cleanupPeriodDays", offer.Current, func(string) {})})
	}
	planned, err := claudecfg.Plan(edits)
	if err != nil {
		return fail("claude settings", editError(err))
	}
	switch {
	case !hasChanges(planned):
		add(undoAction{Name: "claude settings", Status: "skipped", Detail: "nothing of backsight's left"})
	case f.plan:
		add(undoAction{Name: "claude settings", Status: "planned", Detail: changedPaths(planned)})
	default:
		run, fr, err := claudecfg.Runner{PreImages: d.PreImagesDir(), Journal: d.JournalFile(), Command: "uninstall", Now: now}.Apply(edits)
		if err != nil {
			return fail("claude settings", editError(err))
		}
		add(undoAction{Name: "claude settings", Status: "done", Detail: changedPaths(fr) + " (backup copies: run " + run + ")"})
	}
	if offer != nil && offer.Action == "restore" && !f.plan {
		offer.Action = "restored"
	}
	if _, err := os.Stat(d.StateFile()); err == nil && !f.plan { // none on a machine without state
		if err := state.Update(d, "uninstall", func(s *state.State) error {
			s.PluginVersion, s.ShimTarget = "", ""
			if s.Client != nil {
				s.Client.Profile, s.Client.ShimPrevious = "", ""
				if offer != nil && offer.Action == "restored" {
					s.Client.RetentionBefore = nil
				}
			}
			return nil
		}); err != nil {
			return fail("claude settings", err)
		}
	}
	saveRecord(func(u *setup.Undo) { u.ClientProfiles = nil })

	// 3b. Codex, where backsight wired it: its plugins and marketplace, the
	// hook trust Codex leaves behind, and Codex's own memories on again when
	// backsight turned them off.
	codexRemoved := false
	for _, dir := range codexHomes(home, st, rec) {
		name := "codex " + dir
		memories := st.ClientOf(harnessid.Codex) != nil && st.ClientOf(harnessid.Codex).MemoriesOff
		if f.plan {
			detail := "plugins " + strings.Join(harness.CodexPluginIDs(), " and ") + ", their marketplace and their hook trust removed"
			if memories {
				detail += "; Codex's own memories turned on again"
			}
			add(undoAction{Name: name, Status: "planned", Detail: detail})
			continue
		}
		detail, warnings, err := removeCodex(ctx, d, home, dir, "uninstall", memories)
		switch {
		case errors.Is(err, harness.ErrMissing):
			add(undoAction{Name: name, Status: "skipped", Detail: "the codex command was not found"})
			res.Warnings = append(res.Warnings, "codex was not found: remove the plugins by hand once it is back (codex plugin remove "+
				strings.Join(harness.CodexPluginIDs(), "; codex plugin remove ")+"; codex plugin marketplace remove "+harness.CodexMarketplace+")")
			continue
		case err != nil:
			return fail(name, err)
		}
		res.Warnings = append(res.Warnings, warnings...)
		if err := forgetCodex(d, home, dir, "uninstall"); err != nil {
			return fail(name, err)
		}
		add(undoAction{Name: name, Status: "done", Detail: codexRemovedDetail(detail)})
		codexRemoved = true
	}
	saveRecord(func(u *setup.Undo) { u.CodexHomes = nil })

	// 3c. Mistral Vibe, where backsight wired it: the plugin directory and
	// the [tools.backsight_*] approval keys, and the state entry that would
	// keep reading this home's conversations (review round 1, BLOCKER 1:
	// the full uninstall left every Vibe trace behind).
	vibeRemoved := false
	for _, dir := range vibeHomes(home, st, rec) {
		name := "vibe " + dir
		if f.plan {
			add(undoAction{Name: name, Status: "planned", Detail: "the plugin and the [tools.backsight_*] approval keys removed; this Vibe home's conversations no longer read"})
			continue
		}
		detail, warnings, err := removeVibe(ctx, d, home, dir, "uninstall")
		if err != nil {
			return fail(name, err)
		}
		res.Warnings = append(res.Warnings, warnings...)
		if err := forgetVibeHome(d, home, dir, "uninstall", rec); err != nil {
			return fail(name, err)
		}
		add(undoAction{Name: name, Status: "done", Detail: vibeRemovedDetail(detail)})
		vibeRemoved = true
	}
	saveRecord(func(u *setup.Undo) { u.VibeHomes = nil })

	// This machine's shared counts, with the machine id they are named
	// after: before the server stops.
	if f.purgeLocal {
		// One budget for both deletes: the uninstall waits 5 s at most.
		sctx, scancel := uninstallShareContext(ctx)
		add(uninstallSharedCounts(sctx, d, cfg, sec, generation, f.plan))
		add(uninstallMetricsDocument(sctx, d, cfg, sec, generation, f.plan))
		scancel()
	}

	// 4. The server: kept, stopped, or deleted with its data. Its images
	// stay for a later install; how to remove them is said, read before
	// the server's files go.
	imagesCmd := ""
	// Native's Delete removes its Python, venvs and models with the data.
	if res.Server == "delete-data" && cfg.Server.Mode == "local" && deployed != "" && cfg.RuntimeKind() != "native" {
		imagesCmd = runtimeFor(cfg).ImagesRemoveCmd()
	}
	if a, err := uninstallServer(ctx, cfg, res.Server, f.plan); err != nil {
		return fail("server", err)
	} else {
		add(a)
		if a.Status == "done" {
			saveRecord(func(u *setup.Undo) { u.ServerStarted = false })
		}
		if imagesCmd != "" && (a.Status == "done" || a.Status == "planned") {
			res.NextSteps = append(res.NextSteps, "the server's images stay on disk (about 3 GB) for another install to reuse; remove them with: "+imagesCmd)
		}
	}
	// Windows: the folder \<project> the server's and the jobs' tasks were
	// in, which schtasks leaves behind; both tasks are gone now.
	if runtime.GOOS == "windows" {
		tasks := false
		for _, s := range res.Steps {
			tasks = tasks || ((s.Name == "scheduler" || s.Name == "server") && (s.Status == "done" || s.Status == "planned"))
		}
		add(uninstallTaskFolder(cfg.Server.Project, f.plan, tasks, &res))
	}

	// 5. Windows: the user PATH entry, before any file (the order Windows'
	// uninstall follows); then the local files, before the binaries: a
	// failure here still resumes.
	if runtime.GOOS == "windows" {
		a, err := uninstallUserPath(d, f.plan)
		if err != nil {
			return fail("user path", err)
		}
		add(a)
	}
	switch {
	case len(local) == 0:
		add(undoAction{Name: "local files", Status: "skipped", Detail: "no config or state here"})
	case f.purgeLocal:
		var foreign []string
		if f.plan {
			foreign = foreignEntries(d)
		} else {
			releaseLocks()
			var err error
			if foreign, err = purgeLocal(d, trash, keep); err != nil {
				return fail("local files", err)
			}
		}
		detail := strings.Join(local, ", ") + " deleted (config.toml, secrets.toml, the state)"
		if n := queued.total(); n > 0 {
			detail += ", with " + queued.String()
		}
		add(undoAction{Name: "local files", Status: done(f.plan), Detail: detail})
		for _, p := range foreign {
			res.Kept = append(res.Kept, p+": not written by backsight")
		}
		if f.plan && queued.total() > 0 {
			res.Warnings = append(res.Warnings, "--purge-local drops "+queued.String()+" (asks drop_queued): backsight jobs tick sends the queued notes first")
		}
	default:
		add(undoAction{Name: "local files", Status: map[bool]string{true: "planned", false: "kept"}[f.plan], Detail: "kept: " + strings.Join(local, ", ")})
		res.Kept = append(res.Kept, "config.toml and secrets.toml in "+d.Config+" (the server's keys, the LLM key and the backup identity)", "the state in "+d.State+", the backup copies of the files backsight edited included")
	}

	// 6. Last, the command on PATH, the shim, the binaries and the
	// marketplace. A failure here is not resumable (the state may be gone
	// and the binary with it): what is left is listed, to remove by hand.
	a, warn, err := uninstallBinaries(d, trash, keep, f.plan)
	res.Warnings = append(res.Warnings, warn...)
	if err != nil {
		add(undoAction{Name: "binaries", Status: "failed", Detail: errMessage(err)})
		return res, &output.Error{Code: output.Blocked, Message: "binaries: " + errMessage(err) + "; remove by hand: " + strings.Join(stillThere(a.paths), ", ")}
	}
	add(a.undoAction)
	if !f.plan {
		removeIfEmpty(filepath.Join(d.Data, "server"))
		removeIfEmpty(d.Data)
	}
	if trash != nil && len(trash.moved) > 0 {
		res.Trash = trash.moved
		left := "close Claude Code, then delete " + trash.dir
		if err := startCleaner(trash.dir); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%d file(s) in use were moved to %s, and its cleaner did not start (%v): %s", len(trash.moved), trash.dir, err, left))
		} else {
			res.NextSteps = append(res.NextSteps, fmt.Sprintf("%d file(s) in use (Claude Code sessions run the shim) were moved to %s: a cleaner deletes them within %s of their release; if it is still there after, %s",
				len(trash.moved), trash.dir, time.Duration(cleanerTries*(cleanerPings-1))*time.Second, left))
		}
	}
	if res.Server != "delete-data" && deployed != "" {
		res.Kept = append(res.Kept, "the memory server's data (backsight uninstall --delete-data removes it)")
	}
	res.Kept = append(res.Kept, "backups in "+backups+": never deleted")

	if rec != nil && (len(rec.Undo.Timers) > 0 || retired > 0) {
		res.Warnings = append(res.Warnings, "setup retired an older Hindsight install's pieces (hooks, MCP servers or timers): uninstall does not bring them back; run backsight setup --undo first to put them back")
	}
	if f.purgeLocal && res.Server != "delete-data" && deployed != "" {
		res.Warnings = append(res.Warnings, "the kept server's database password now lives only in "+keptEnv(runtimeFor(cfg))+": keep that file to reach its data again")
	}
	if !f.plan {
		releaseLocks()
		cleanLocks(d, local)
	}
	if len(profiles) > 0 {
		res.NextSteps = append(res.NextSteps, "restart Claude Code (or /reload-plugins): its sessions still run the removed plugin")
	}
	if codexRemoved {
		res.NextSteps = append(res.NextSteps, "restart Codex: its open sessions still run the removed plugins")
	}
	if vibeRemoved {
		res.NextSteps = append(res.NextSteps, "restart Mistral Vibe so it unloads backsight's plugin")
	}
	return res, nil
}

func (r uninstallResult) flag() string {
	if r.Server == "stop" {
		return "--stop"
	}
	return "--delete-data"
}

// wiredProfiles are the Claude Code directories (absolute) backsight's
// plugin may be in: the one client install recorded and those setup wired.
func wiredProfiles(home string, st state.State, rec *setup.Record) []string {
	var out []string
	addOne := func(p string) {
		if p = filepath.Clean(p); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	if st.PluginVersion != "" {
		p := filepath.Join(home, ".claude")
		if rp := st.ProfileOf(harness.ClaudeCode); rp != "" {
			p = rp
		}
		addOne(p)
	}
	if rec != nil {
		for _, p := range rec.Undo.ClientProfiles {
			addOne(p)
		}
	}
	return out
}

// profileGetenv locates a profile as Claude Code would with it.
func profileGetenv(home, profile string) func(string) string {
	return func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" && !isDefaultProfile(home, profile) {
			return profile
		}
		return ""
	}
}

// retentionOfferFor is the retention backsight raised, read from the
// profile client install wired; nil when backsight never changed it.
func retentionOfferFor(home string, st state.State, rec *setup.Record, cfg config.Config) *retentionOffer {
	if st.Client == nil || len(st.Client.RetentionBefore) == 0 {
		return nil
	}
	prof := filepath.Join(home, ".claude")
	if p := st.ProfileOf(harness.ClaudeCode); p != "" {
		prof = p
	}
	settings := claudecode.Locate(home, profileGetenv(home, prof)).Settings
	raw, err := os.ReadFile(settings)
	if err != nil {
		return nil
	}
	cur, there, err := claudecfg.Get(raw, []string{"cleanupPeriodDays"})
	if err != nil || !there {
		return nil // removed since: nothing of backsight's is left
	}
	now, _ := json.Marshal(cur)
	before := canonJSON(string(st.Client.RetentionBefore))
	if before == "" {
		before = "null"
	}
	if string(now) == before {
		return nil
	}
	o := &retentionOffer{Settings: settings, Before: before, Current: string(now), Action: "changed_since"}
	var wrote []string
	if cfg.Clients.ClaudeCode.RetentionDays > 0 {
		wrote = append(wrote, fmt.Sprint(cfg.Clients.ClaudeCode.RetentionDays))
	}
	if rec != nil {
		for _, v := range rec.Undo.Retention {
			wrote = append(wrote, canonJSON(v))
		}
	}
	if slices.Contains(wrote, string(now)) {
		o.Action = "kept"
	}
	return o
}

func showJSON(v string) string {
	if v == "null" {
		return "Claude Code's default (30 days)"
	}
	return v + " days"
}

// removeRules drops the memory tools' permission rules (SPEC §5): the
// tools are gone with the plugin.
func removeRules(doc []byte) ([]byte, []claudecfg.Change, error) {
	if _, there, err := claudecfg.Get(doc, []string{"permissions", "allow"}); err != nil || !there {
		return doc, nil, err
	}
	return claudecfg.RemoveWhere(doc, []string{"permissions", "allow"}, func(_ string, v any) bool {
		s, _ := v.(string)
		return slices.Contains(claudeCode.ToolNames(), s)
	})
}

func hasChanges(fr []claudecfg.FileResult) bool {
	for _, f := range fr {
		if len(f.Changes) > 0 {
			return true
		}
	}
	return false
}

// uninstallScheduler removes the jobs entries through jobs uninstall,
// when any was installed.
func uninstallScheduler(ctx context.Context, plan bool, st state.State) (undoAction, error) {
	a := undoAction{Name: "scheduler"}
	p := subcommand(ctx, "jobs", "uninstall", "--plan")
	if p.Err != nil {
		return a, p.Err
	}
	var r jobsInstallResult
	_ = json.Unmarshal(p.Data, &r)
	var there []string
	for _, f := range r.Files {
		if _, err := os.Lstat(f.Target); err == nil {
			there = append(there, f.Target)
		}
	}
	if st.Scheduler == nil && len(there) == 0 {
		a.Status, a.Detail = "skipped", "no entries"
		return a, nil
	}
	// systemd: the services too, once their timers are off (disable
	// --now stops a timer, not the job it started).
	var services []string
	if r.Kind == "systemd" {
		for _, f := range r.Files {
			if strings.HasSuffix(f.Target, ".service") {
				services = append(services, filepath.Base(f.Target))
			}
		}
	}
	if !plan {
		if out := subcommand(ctx, "jobs", "uninstall"); out.Err != nil {
			return a, out.Err
		}
		if len(services) > 0 {
			args := append([]string{"--user", "stop"}, services...)
			if out, err := sysRunner.Run(ctx, "systemctl", args...); err != nil && !notLoaded(string(out)) {
				return a, fmt.Errorf("systemctl --user stop %s: %w %s", strings.Join(services, " "), err, strings.TrimSpace(string(out)))
			}
		}
	}
	a.Status, a.Detail = done(plan), "jobs tick and jobs maintain entries removed ("+strings.Join(there, ", ")+")"
	if len(services) > 0 {
		a.Detail += ", " + strings.Join(services, " and ") + " stopped"
	}
	return a, nil
}

// jobLocks are the locks jobs tick and jobs maintain hold while they run.
var jobLocks = []string{"job-tick", "job-maintain"}

// waitForJobs takes the jobs' locks, waiting up to jobLockWait for a
// running one to finish: none runs, and none starts, while uninstall
// removes what it uses. Still held after the wait → exit 20, nothing
// changed. The release functions come back even on error.
func waitForJobs(ctx context.Context, d paths.Dirs, say func(string)) ([]func(), error) {
	var unlocks []func()
	deadline := time.Now().Add(jobLockWait)
	said := map[string]bool{}
	for _, name := range jobLocks {
		path := filepath.Join(d.LocksDir(), name+".lock")
		for {
			l, _, err := state.Acquire(path, "uninstall")
			if err == nil {
				unlocks = append(unlocks, func() { _ = l.Release() })
				break
			}
			var held *state.HeldError
			if !errors.As(err, &held) {
				return unlocks, blocked(err)
			}
			if !said[name] {
				said[name] = true
				say(fmt.Sprintf("waiting up to %s for %s (pid %d) to finish...", jobLockWait, held.Owner.Command, held.Owner.PID))
			}
			if time.Now().After(deadline) {
				return unlocks, &output.Error{Code: output.Blocked, Message: fmt.Sprintf("%s is still running after %s (%s): nothing was changed; rerun once it finishes",
					held.Owner.Command, jobLockWait, held.Error())}
			}
			jobLockWaitHook()
			select {
			case <-ctx.Done():
				return unlocks, blocked(ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	return unlocks, nil
}

// cleanLocks leaves no locks or state directory behind when there was no
// state before uninstall (local lists what existed then).
func cleanLocks(d paths.Dirs, local []string) {
	if !slices.Contains(local, d.State) {
		removeIfEmpty(d.LocksDir())
		removeIfEmpty(d.State)
	}
}

// pendingWrites is what has not reached the server yet (doctor's writes check).
type pendingWrites struct{ notes, qSessions, qNotes int }

func queuedWrites(d paths.Dirs) pendingWrites {
	ob := retain.Outbox{Path: filepath.Join(d.OutboxDir(), "notes.jsonl"), QuarantinePath: filepath.Join(d.QuarantineDir(), "notes.jsonl")}
	var q pendingWrites
	q.notes, _ = ob.Pending()
	q.qNotes, _ = ob.Quarantined()
	sessions, _ := retain.QuarantinedSessions(d.CursorsDir())
	q.qSessions = len(sessions)
	return q
}

func (q pendingWrites) total() int { return q.notes + q.qSessions + q.qNotes }

func (q pendingWrites) String() string {
	return fmt.Sprintf("%d note(s) queued, %d session(s) and %d note(s) quarantined", q.notes, q.qSessions, q.qNotes)
}

// indexFileRE are the files the metrics index keeps in <state>/index:
// metrics.db and the metrics-v<N>.db of a newer index beside it, each with
// its -wal, -shm and -journal, its .corrupt set-aside and its
// .tmp-<pid>-<random> build; the recovery state and the locks.
var indexFileRE = regexp.MustCompile(`^(metrics(-v[0-9]+)?\.db(\.corrupt|\.tmp-[0-9]+-[0-9a-f]+)?(-wal|-shm|-journal)?|status\.json|status\.lock|rebuild\.lock)$`)

// secretsCopyRE: the copy of secrets.toml backup identity rotate keeps
// beside it, secrets.toml.bak-<UTC timestamp>.
var secretsCopyRE = regexp.MustCompile(`^secrets\.toml\.bak-[0-9]{8}T[0-9]{6}Z$`)

// ownEntry reports whether name, directly in dir, is one backsight writes.
func ownEntry(d paths.Dirs, dir, name string) bool {
	if strings.HasPrefix(name, ".") && strings.Contains(name, ".tmp-") {
		return true // an atomic write's temporary file
	}
	var own []string
	switch dir {
	case d.IndexDir():
		return indexFileRE.MatchString(name)
	case d.Config:
		if secretsCopyRE.MatchString(name) {
			return true // backup identity rotate's copy of secrets.toml
		}
		own = []string{d.ConfigFile(), d.SecretsFile()}
	case d.State:
		if strings.HasPrefix(name, "update-") {
			return true // an update's staging directory
		}
		own = []string{d.StateFile(), d.LocksDir(), d.MaintenanceLock(), d.CursorsDir(), d.SessionsDir(), d.SentIndexDir(),
			d.OutboxDir(), d.QuarantineDir(), d.JournalFile(), d.PreImagesDir(), d.TelemetryDir(), d.EntitiesFile(), d.SetupFile(),
			d.RestoreMarker(), d.UpdateMarker(), d.UpdateSnapshot(), d.BankTemplateFile(), d.BriefingTriggerFile(), d.AttributionDir(), d.FamiliesFile(), d.ConnectDir(), d.FeedbackDir(),
			d.IndexDir(), d.MetricsDir(), d.DashboardDir()}
		for _, n := range []string{"staging", "logs", "breaker.json", "reach.json", "states-check.json", "split-sessions.json", "gone-held.json", "released-held.json", "release-marks.json", "folds.json", "gone-projects.json", "resent-failed.json", "dismissed-failed.json", "doctor-snapshot.json", "machine_id", "reattribute.jsonl", "reattribute.json", "noise-history.jsonl", "transcript-days.jsonl", serverCheckStamp} {
			own = append(own, filepath.Join(d.State, n))
		}
		if runtime.GOOS == "windows" {
			own = append(own, filepath.Join(d.State, "tasks")) // the jobs' task files (jobs install)
		}
	}
	return slices.Contains(own, filepath.Join(dir, name))
}

// foreignEntries are the entries of the config and state directories that
// backsight did not write: --purge-local keeps them.
func foreignEntries(d paths.Dirs) []string {
	var out []string
	for _, dir := range []string{d.Config, d.State, d.IndexDir()} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if !ownEntry(d, dir, e.Name()) {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
	}
	return out
}

// purgeLocal deletes what backsight wrote in the config and state
// directories, never the backups (keep) nor an entry it did not write,
// which it returns.
func purgeLocal(d paths.Dirs, trash *trashBin, keep []string) ([]string, error) {
	foreign := foreignEntries(d)
	// The index directory first: its own files go one by one, so that a
	// file of another hand in it stays, and the state directory's pass
	// leaves the directory to it.
	for _, dir := range []string{d.IndexDir(), d.Config, d.State} {
		ents, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return foreign, err
		}
		for _, e := range ents {
			if dir == d.State && e.Name() == filepath.Base(d.IndexDir()) {
				continue
			}
			if ownEntry(d, dir, e.Name()) {
				if err := removeAllExcept(filepath.Join(dir, e.Name()), trash, keep...); err != nil {
					return foreign, err
				}
			}
		}
		removeIfEmpty(dir)
	}
	return foreign, nil
}

// uninstallSharedCounts deletes this machine's shared counts document
// from the server this PC joined, for an uninstall that deletes the
// machine id it is named after: the other machines would weigh it for 30
// more days. Skipped when this machine never sent one, another server
// answers at the joined address, or connect moved this PC to another
// server since uninstall read its config. A server that fails or does not answer
// within uninstallShareBudget keeps it (status kept, one line: the
// server's answer folded onto it): the uninstall goes on.
func uninstallSharedCounts(ctx context.Context, d paths.Dirs, cfg config.Config, sec config.Secrets, generation int, plan bool) undoAction {
	a := undoAction{Name: "shared counts"}
	machine := retain.ReadMachineID(d.State)
	if _, err := os.Stat(feedback.SharedUploadFile(d.FeedbackDir())); machine == "" || errors.Is(err, fs.ErrNotExist) {
		a.Status, a.Detail = "skipped", "this machine never shared its counts"
		return a
	}
	if otherServer(d, cfg) != nil {
		a.Status, a.Detail = "skipped", "another server answers at "+cfg.Server.URL+": nothing is deleted there (the other machines ignore this machine's counts after 30 days)"
		return a
	}
	id := sharedDocPrefix + machine
	if plan {
		a.Status, a.Detail = "planned", "this machine's counts ("+id+") deleted from the server"
		return a
	}
	if err := sendsGate(d, generation)(); err != nil {
		a.Status, a.Detail = "skipped", startedOverText(err, "uninstall")+": nothing is deleted on "+cfg.Server.URL
		return a
	}
	ctx, cancel := context.WithTimeout(ctx, uninstallShareBudget)
	defer cancel()
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, uninstallShareBudget)
	if err == nil {
		err = retain.DeleteControlDocument(ctx, cl, cfg.Server.Bank, id)
	}
	if err != nil {
		a.Status, a.Detail = "kept", "this machine's counts ("+id+") stay on the server, "+strings.Join(strings.Fields(errMessage(err)), " ")+": the other machines ignore them after 30 days"
		return a
	}
	a.Status, a.Detail = "done", "this machine's counts ("+id+") deleted from the server"
	return a
}

// uninstallMetricsDocument deletes this machine's daily figures document
// from the server this PC joined, under uninstallSharedCounts's rules:
// skipped when this machine never tried to publish one (no publish
// record), another server answers at the joined address, or connect moved
// this PC since uninstall read its config; kept with one line when the
// server fails or does not answer within uninstallShareBudget. A record of
// failures only is no proof that nothing was sent: a send whose record
// could not be saved leaves it as it was, so the delete is asked for (a
// document that is not there deletes as done).
func uninstallMetricsDocument(ctx context.Context, d paths.Dirs, cfg config.Config, sec config.Secrets, generation int, plan bool) undoAction {
	a := undoAction{Name: "daily figures"}
	machine := retain.ReadMachineID(d.State)
	rec, ok := machines.LoadPublished(d.MetricsDir())
	if machine == "" || !ok {
		a.Status, a.Detail = "skipped", "this machine never shared its daily figures"
		return a
	}
	// A record of failures only: the delete is asked for, the line says
	// the document may not have been there.
	unsure := ""
	if rec.At.IsZero() {
		unsure = " (no send of them was recorded, only failures: there may have been none)"
	}
	if otherServer(d, cfg) != nil {
		a.Status, a.Detail = "skipped", "another server answers at "+cfg.Server.URL+": nothing is deleted there (the other machines ignore this machine's figures after 30 days)"
		return a
	}
	id := machines.DocPrefix + machine
	if plan {
		a.Status, a.Detail = "planned", "this machine's daily figures ("+id+") deleted from the server"+unsure
		return a
	}
	if err := sendsGate(d, generation)(); err != nil {
		a.Status, a.Detail = "skipped", startedOverText(err, "uninstall")+": nothing is deleted on "+cfg.Server.URL
		return a
	}
	ctx, cancel := context.WithTimeout(ctx, uninstallShareBudget)
	defer cancel()
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, uninstallShareBudget)
	if err == nil {
		err = retain.DeleteControlDocument(ctx, cl, cfg.Server.Bank, id)
	}
	if err != nil {
		a.Status, a.Detail = "kept", "this machine's daily figures ("+id+") stay on the server, "+strings.Join(strings.Fields(errMessage(err)), " ")+": the other machines ignore them after 30 days"
		return a
	}
	a.Status, a.Detail = "done", "this machine's daily figures ("+id+") deleted from the server"+unsure
	return a
}

func uninstallServer(ctx context.Context, cfg config.Config, mode string, plan bool) (undoAction, error) {
	a := undoAction{Name: "server"}
	if cfg.Server.Mode != "local" {
		a.Status, a.Detail = "skipped", "the server runs on another machine ("+cfg.Server.URL+"): uninstall it there"
		return a, nil
	}
	rt := runtimeFor(cfg)
	deployed, err := rt.Deployed()
	if err != nil {
		return a, err
	}
	if deployed == "" {
		a.Status, a.Detail = "skipped", "no server installed here"
		return a, nil
	}
	if n, ok := rt.(server.Native); ok && mode == "keep" {
		return nativeKept(ctx, n, plan)
	}
	if mode == "keep" {
		a.Status, a.Detail = "kept", "it keeps its memories; stop it by hand with: "+rt.StopCmd()
		return a, nil
	}
	if plan {
		a.Status = "planned"
		a.Detail = map[string]string{"stop": "stopped, its data kept", "delete-data": "deleted with every memory in bank " + cfg.Server.Bank + " (asks for the bank id); backups kept"}[mode]
		return a, nil
	}
	// The caller holds the server lock.
	if mode == "stop" {
		stop := rt.Stop
		if n, ok := rt.(server.Native); ok && runtime.GOOS == "windows" {
			stop = n.Unregister // its task runs the shim this uninstall removes
		}
		if err := stop(ctx); err != nil {
			return a, err
		}
		a.Status, a.Detail = "done", "stopped, its data kept"
		return a, nil
	}
	if err := rt.Delete(ctx); err != nil {
		return a, err
	}
	removeIfEmpty(cfg.Server.ComposeDir)
	a.Status, a.Detail = "done", "deleted with every memory in bank "+cfg.Server.Bank+"; backups kept"
	return a, nil
}

// nativeKept is uninstall's default on the native runtime (Review Focus
// 5): the db unit's ExecStartPre is backsight's guard (server
// native-check), which this uninstall removes with the shim, so a unit
// left enabled would fail at its next start (boot, Restart=). Both units
// are stopped and disabled instead; the data stays.
//
// On Windows the scheduled task runs backsight itself: it is deleted (the
// supervisor stopped first), task.xml and the data kept for a later
// server start.
func nativeKept(ctx context.Context, n server.Native, plan bool) (undoAction, error) {
	a := undoAction{Name: "server", Status: "planned",
		Detail: "stopped and disabled: its guard is backsight, which this uninstall removes; its data is kept in " + n.Home()}
	stop := n.Stop
	if runtime.GOOS == "windows" {
		a.Detail = "stopped and its scheduled task " + n.TaskName() + " deleted: the task runs backsight, which this uninstall removes; its data is kept in " + n.Root()
		stop = n.Unregister
	}
	if plan {
		return a, nil
	}
	// The caller holds the server lock.
	if err := stop(ctx); err != nil {
		return a, err
	}
	a.Status = "done"
	return a, nil
}

// binariesAction is the binaries step and the paths it removes.
type binariesAction struct {
	undoAction
	paths []string
}

// uninstallBinaries removes the command on PATH when it is backsight's
// link, then <data>/bin (shim and versioned binaries) and the marketplace.
// A command on PATH that is not that link stays, with a warning.
func uninstallBinaries(d paths.Dirs, trash *trashBin, keep []string, plan bool) (binariesAction, []string, error) {
	a := binariesAction{undoAction: undoAction{Name: "binaries"}}
	var warn []string
	bin, mkt := filepath.Join(d.Data, "bin"), filepath.Join(d.Data, "marketplace")
	link, olds := "", []string(nil)
	if runtime.GOOS == "windows" && d.Bin != "" {
		// A copy of the shim: any file there is backsight's (install
		// refuses another), anything else stays. Its .old-<n> copies
		// (a swap from that running command renamed it aside) go with it.
		if p, ours, there := windowsPathCommand(d); ours {
			link, olds = p, shimCopies(p)
			a.paths = append(append(a.paths, p), olds...)
		} else if there {
			warn = append(warn, p+" is not backsight's copy of the shim: kept; remove it by hand if it is an old backsight")
		}
	}
	if runtime.GOOS != "windows" && d.Bin != "" {
		p := filepath.Join(d.Bin, "backsight")
		if _, err := os.Lstat(p); err == nil {
			dest, err := os.Readlink(p)
			if err == nil && !filepath.IsAbs(dest) {
				dest = filepath.Join(d.Bin, dest)
			}
			if err == nil && strings.HasPrefix(filepath.Clean(dest), bin+string(filepath.Separator)) {
				link = p
				a.paths = append(a.paths, p)
			} else {
				warn = append(warn, p+" is not backsight's link into "+bin+": kept; remove it by hand if it is an old backsight")
			}
		}
	}
	for _, p := range []string{bin, mkt} {
		if _, err := os.Lstat(p); err == nil {
			a.paths = append(a.paths, p)
		}
	}
	if len(a.paths) == 0 {
		a.Status, a.Detail = "skipped", "none installed"
		return a, warn, nil
	}
	if !plan {
		if link != "" {
			if err := trash.remove(link); err != nil {
				return a, warn, err
			}
			if runtime.GOOS == "windows" {
				// Its .old-<n> copies and the signed checksums the copy
				// carries (pointShimWindows), then backsight's own
				// directory there.
				rm := slices.Clone(olds)
				for _, name := range []string{selfcheck.ChecksumsFile, selfcheck.SignatureFile} {
					rm = append(rm, filepath.Join(d.Bin, name))
				}
				for _, p := range rm {
					if err := trash.remove(p); err != nil {
						return a, warn, err
					}
				}
				removeIfEmpty(d.Bin)
			}
		}
		for _, p := range []string{bin, mkt} {
			if err := removeAllExcept(p, trash, keep...); err != nil {
				return a, warn, err
			}
		}
	}
	a.Status, a.Detail = done(plan), strings.Join(a.paths, ", ")
	return a, warn, nil
}

// stillThere are the paths that exist.
func stillThere(list []string) []string {
	var out []string
	for _, p := range list {
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// removeAllExcept removes root and everything under it, except the keep
// paths and the directories that lead to them. A keep path is also
// compared through its symlinks, so a backup directory reached by a link
// into root is kept.
func removeAllExcept(root string, trash *trashBin, keep ...string) error {
	var keeps []string
	for _, k := range keep {
		keeps = append(keeps, filepath.Clean(k))
		if r, err := filepath.EvalSymlinks(k); err == nil {
			keeps = append(keeps, r)
		}
	}
	return removeKeeping(filepath.Clean(root), keeps, trash)
}

func removeKeeping(root string, keeps []string, trash *trashBin) error {
	real := root
	if r, err := filepath.EvalSymlinks(root); err == nil {
		real = r
	}
	inside := false
	for _, k := range keeps {
		for _, base := range []string{root, real} {
			rel, err := filepath.Rel(base, k)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			if rel == "." {
				return nil
			}
			inside = true
		}
	}
	if !inside {
		return trash.removeAll(root) // a link is removed, never what it points at
	}
	ents, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := removeKeeping(filepath.Join(root, e.Name()), keeps, trash); err != nil {
			return err
		}
	}
	removeIfEmpty(root)
	return nil
}

// removeAll is os.RemoveAll with an error that is safe to print: Go
// 1.26.0's can return one whose Error() panics (an internal errSymlink,
// for a link it could not remove from a read-only directory).
func removeAll(p string) error {
	if err := os.RemoveAll(p); err != nil {
		return printable(err, p)
	}
	return nil
}

func printable(err error, p string) (out error) {
	defer func() {
		if recover() != nil {
			out = fmt.Errorf("cannot remove everything under %s", p)
		}
	}()
	_ = err.Error()
	return err
}

// trashBin is where uninstall moves, on Windows, what it cannot delete
// because a program holds it (a Claude Code session runs the shim): a
// running or open file can be renamed there. A nil trashBin (other
// systems, a plan) removes as removeAll does.
type trashBin struct {
	dir   string
	moved []string // what went there, as <dir>\<n>-<base>
}

// remove removes the file or link p (gone already: done), moving it to
// the trash when held.
func (t *trashBin) remove(p string) error {
	err := os.Remove(p)
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		return nil
	case t != nil && heldError(err):
		return t.move(p)
	}
	return err
}

// removeAll is removeAll(p), then, for what a program held, a pass that
// moves each held file to the trash and removes the directories left.
func (t *trashBin) removeAll(p string) error {
	err := removeAll(p)
	if err == nil || t == nil {
		return err
	}
	return t.sweep(p)
}

func (t *trashBin) sweep(p string) error {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&fs.ModeSymlink != 0 {
		return t.remove(p)
	}
	ents, err := os.ReadDir(p)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if err := t.sweep(filepath.Join(p, e.Name())); err != nil {
			return err
		}
	}
	return t.remove(p) // a directory a program works in is moved whole
}

// move renames p to the first free <dir>\<n>-<base>. A rename that meets a
// handle without FILE_SHARE_DELETE (an antivirus scan of the shim a
// session just started) is retried for fsutil.RetryFor.
func (t *trashBin) move(p string) error {
	if err := os.MkdirAll(t.dir, 0o700); err != nil {
		return err
	}
	for n := 1; ; n++ {
		dst := filepath.Join(t.dir, fmt.Sprintf("%d-%s", n, filepath.Base(p)))
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := fsutil.RenameRetry(p, dst); err != nil {
			return fmt.Errorf("%s is in use and cannot be moved to %s either: %w", p, t.dir, err)
		}
		t.moved = append(t.moved, dst)
		return nil
	}
}

// windowsPathCommand is <bin>\backsight.exe: ours when it is a plain file
// (a copy of the shim), there when anything is at that name.
func windowsPathCommand(d paths.Dirs) (p string, ours, there bool) {
	p = pathCommand(d.Bin)
	fi, err := os.Lstat(p)
	if err != nil {
		return p, false, false
	}
	return p, fi.Mode().IsRegular(), true
}

// uninstallUserPath removes <bin>, backsight's directory, from the user
// PATH (HKCU) on Windows, and no other entry; kept while a file that is
// not backsight's copy stays at <bin>\backsight.exe.
func uninstallUserPath(d paths.Dirs, plan bool) (undoAction, error) {
	a := undoAction{Name: "user path"}
	if _, ours, there := windowsPathCommand(d); there && !ours {
		a.Status, a.Detail = "kept", d.Bin+" stays on the user PATH: "+pathCommand(d.Bin)+" is not backsight's"
		return a, nil
	}
	has, err := userPathHas(d.Bin)
	if err != nil {
		return a, err
	}
	if !has {
		a.Status, a.Detail = "skipped", d.Bin+" is not on the user PATH"
		return a, nil
	}
	if !plan {
		removed, err := removeUserPath(d.Bin)
		if err != nil {
			return a, fmt.Errorf("removing %s from the user PATH: %w", d.Bin, err)
		}
		if !removed {
			a.Status, a.Detail = "kept", d.Bin+" stays on the user PATH: no entry of it could be removed"
			return a, nil
		}
	}
	a.Status, a.Detail = done(plan), d.Bin+" removed from the user PATH (its other entries kept)"
	return a, nil
}

// uninstallTaskFolder deletes Task Scheduler's folder \<project> once its
// tasks are gone (tasks: a step removed one, or plans to). One still
// holding a task is refused by Task Scheduler and kept, with a warning
// naming it; none there is skipped.
func uninstallTaskFolder(project string, plan, tasks bool, res *uninstallResult) undoAction {
	a := undoAction{Name: "task folder", Status: done(plan), Detail: `Task Scheduler's folder \` + project + " deleted"}
	if plan {
		if !tasks {
			a.Status, a.Detail = "skipped", "no task of backsight's here"
		}
		return a
	}
	deleted, err := deleteTaskFolder(project)
	switch {
	case err != nil:
		a.Status, a.Detail = "kept", err.Error()
		res.Warnings = append(res.Warnings, `Task Scheduler's folder \`+project+" stays ("+err.Error()+"): delete it in Task Scheduler once its tasks are gone")
	case !deleted:
		a.Status, a.Detail = "skipped", `no folder \`+project+" in Task Scheduler"
	}
	return a
}

func removeIfEmpty(dir string) {
	if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 {
		_ = os.Remove(dir)
	}
}

// retiredRuns counts setup's config runs that retired reference pieces.
func retiredRuns(d paths.Dirs, rec *setup.Record) int {
	n := 0
	for _, ts := range rec.Undo.ConfigRuns {
		if m, err := claudecfg.LoadManifest(d.PreImagesDir(), ts); err == nil && m.Command == "client retire" {
			n++
		}
	}
	return n
}

func uninstallText(st termstyle.Style, r uninstallResult) string {
	var b strings.Builder
	for _, a := range r.Steps {
		fmt.Fprintf(&b, "%s %s", statusCell(st, a.Status, 8), a.Name)
		if a.Detail != "" {
			b.WriteString(": " + a.Detail)
		}
		b.WriteString("\n")
	}
	if o := r.Retention; o != nil {
		switch o.Action {
		case "kept":
			fmt.Fprintf(&b, "%s transcript retention %s days (it was %s): --answer retention=restore puts it back\n", statusCell(st, "kept", 8), o.Current, showJSON(o.Before))
		case "restore", "restored":
			fmt.Fprintf(&b, "%s transcript retention back to %s\n", statusCell(st, map[bool]string{true: "planned", false: "done"}[r.Plan], 8), showJSON(o.Before))
		case "changed_since":
			fmt.Fprintf(&b, "%s transcript retention %s days: changed since backsight set it\n", statusCell(st, "kept", 8), o.Current)
		}
	}
	for _, k := range r.Kept {
		b.WriteString(st.Paint(termstyle.Secondary, "kept:") + " " + k + "\n")
	}
	for _, w := range r.Warnings {
		b.WriteString(st.Paint(termstyle.Warn, "warning:") + " " + w + "\n")
	}
	for _, n := range r.NextSteps {
		b.WriteString(st.Paint(termstyle.Label, "next:") + " " + n + "\n")
	}
	return b.String()
}
