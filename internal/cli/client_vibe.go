package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/claudecfg"
	"github.com/Barben360/backsight/internal/codexcfg"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// Mistral Vibe's wiring (block 9, https://github.com/Barben360/backsight/issues/511;
// 0104 D1 home, D2 delivery, D5 approvals, D8 minimum version):
// client install --vibe, client uninstall --vibe, and what uninstall and
// setup --undo remove. Codex's is client_codex.go's; what differs is named
// in each function.

// vibeWired is the Mistral Vibe home client install wired (absolute), ""
// with false when Vibe is not wired.
func vibeWired(home string, st state.State) (string, bool) {
	c := st.ClientOf(harnessid.Vibe)
	if c == nil || c.PluginVersion == "" {
		return "", false
	}
	return vibe.Locate(harness.Env{Home: home, Profile: c.Profile}).Dir, true
}

// vibeHomeFor is the Vibe home a command acts on (absolute): the flag when
// given, else the one recorded at install, else the shell's (0104 D1:
// resolved once, then recorded).
func vibeHomeFor(d paths.Dirs, home, flag string) (string, error) {
	if flag == "" {
		if st, err := state.Load(d.StateFile()); err == nil {
			if dir, ok := vibeWired(home, st); ok {
				return dir, nil
			}
		}
	}
	dir, err := vibe.ShellHome(home, flag, os.Getenv)
	if err != nil {
		return "", &output.Error{Code: output.Usage, Message: err.Error()}
	}
	return dir, nil
}

// vibeProfile is dir as recorded: "" for ~/.vibe.
func vibeProfile(home, dir string) string {
	if vibe.IsDefaultProfile(home, dir) {
		return ""
	}
	return dir
}

// refuseVibeMove refuses to wire the Vibe home dir while backsight is
// still installed in the one recorded, another: recording dir would leave
// that one wired and out of uninstall's reach (client_codex.go's
// refuseCodexMove, for Vibe's plugin directory).
func refuseVibeMove(ctx context.Context, home, dir string, st state.State) error {
	wired, ok := vibeWired(home, st)
	if !ok || filepath.Clean(wired) == filepath.Clean(dir) {
		return nil
	}
	if a, errA := os.Stat(wired); errA == nil {
		if b, errB := os.Stat(dir); errB == nil && os.SameFile(a, b) {
			return nil
		}
	}
	there, err := vibe.Installed(ctx, harnessEnv(vibe, home, vibeProfile(home, wired)))
	if err != nil {
		return blocked(fmt.Errorf("checking the Mistral Vibe home backsight is wired to (%s): %w", wired, err))
	}
	if !there {
		return nil
	}
	return &output.Error{Code: output.Blocked,
		Message: "backsight is wired into the Mistral Vibe home " + wired + ", not " + dir + ": wiring " + dir + " would leave " + wired +
			" wired, out of uninstall's reach. Run backsight client uninstall --vibe --vibe-home " + wired + " first, then run this again",
		Resume: "backsight client install --vibe --vibe-home " + dir}
}

func needsVibe(msg string) error {
	t := vibe.Texts()
	return &output.Error{Code: output.NeedsUser, Message: msg, Actions: []output.Action{
		{Kind: "install", Cmd: t.InstallCmd, Why: t.InstallWhy},
		{Kind: "run_as_user", Cmd: "backsight client install --vibe", Why: "then wire Mistral Vibe again"},
	}, Resume: "backsight client install --vibe"}
}

// vibeNameClash is the user MCP server of dir's config.toml whose name
// normalizes to backsight's, "" when none: install refuses it (setup
// refuses, doctor's vibe-mcp-name check warns), because its tools would
// take the mcp_backsight.* names and backsight's pre-tool hook would
// inject the _backsight_session argument into their calls (0104 D3, the
// injection surface).
func vibeNameClash(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	names, err := vibecfg.MCPServerNames(raw)
	if err != nil {
		return "", err
	}
	var clashes []string
	for _, n := range names {
		if vibecfg.NormalizeServerName(n) == harness.VibeServer {
			clashes = append(clashes, n)
		}
	}
	return strings.Join(clashes, ", "), nil
}

// clientVibeGOOS is the OS client install --vibe wires on; tests replace
// it (doctorGOOS's and setupGOOS's pattern).
var clientVibeGOOS = runtime.GOOS

// vibeGitBash is the bash.exe Vibe would run backsight's Windows hook
// commands through, "" when none is discoverable (harness.VibeGitBash,
// mirroring Vibe's own discovery); tests replace it.
var vibeGitBash = func() string {
	return harness.VibeGitBash(harness.VibeGitBashProbe{
		Getenv: os.Getenv,
		Exists: func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && fi.Mode().IsRegular()
		},
	})
}

// clientInstallVibe wires Mistral Vibe: the shim (shared with Claude
// Code), the plugin generated in the Vibe home, the four [tools.backsight_*]
// approval keys written to its config.toml through the config editor
// (0104 D5: required under the default policy, annotations are not
// honored), and the Vibe home recorded with what doctor's checks read. A
// user MCP server named backsight is refused, named. On Windows the
// install first checks Git Bash is discoverable (phase 3b): backsight's
// hook commands are sh-form, and Vibe runs them through the shell its
// command environment resolves — Git Bash when one is found, another
// shell otherwise, where the sh-form commands would fail.
func clientInstallVibe(ctx context.Context, flag string, plan bool) (clientInstallResult, error) {
	res := clientInstallResult{Plan: plan, Steps: []installStep{}, Client: harnessid.Vibe}
	if clientVibeGOOS == "windows" && vibeGitBash() == "" {
		return res, &output.Error{Code: output.NeedsUser,
			Message: "client install --vibe on Windows needs Git Bash to run backsight's hook commands, and no bash.exe was found on PATH, next to git.exe, or in the standard Git for Windows install folders",
			Actions: []output.Action{{Kind: "install", Cmd: "winget install --id Git.Git",
				Why: "installs Git for Windows, whose bash.exe Vibe runs backsight's hooks through"}},
			Resume: "backsight client install --vibe"}
	}
	c, err := loadClientEnv("")
	if err != nil {
		return res, err
	}
	_, home, err := machine()
	if err != nil {
		return res, err
	}
	dir, err := vibeHomeFor(c.dirs, home, flag)
	if err != nil {
		return res, err
	}
	res.Profile = dir
	profile := vibeProfile(home, dir)
	env := harnessEnv(vibe, home, profile)
	add := func(name, status, detail string) { res.Steps = append(res.Steps, installStep{name, status, detail}) }
	did := func(changed bool) string {
		switch {
		case plan && changed:
			return "planned"
		case changed:
			return "done"
		}
		return "unchanged"
	}
	if !plan {
		l, _, err := state.Acquire(filepath.Join(c.dirs.LocksDir(), "client-install.lock"), "client install")
		if err != nil {
			return res, &output.Error{Code: output.Blocked, Message: "another client install is running"}
		}
		defer func() { _ = l.Release() }()
	}
	before, _ := state.Load(c.dirs.StateFile())
	if err := refuseVibeMove(ctx, home, dir, before); err != nil {
		return res, err
	}

	// 1. A recent enough vibe (0104 D8).
	version, err := vibe.Detect(ctx, env)
	if err != nil {
		return res, needsVibe("the vibe command is missing or failed: " + err.Error())
	}
	minimum := vibe.MinVersionFor(clientVibeGOOS)
	if !atLeast(version, minimum) {
		return res, needsVibe(fmt.Sprintf("Mistral Vibe %s is older than %s, the oldest version backsight was verified on", version, minimum))
	}
	add("vibe", "done", version+" in "+dir)

	// 2. No server of the user's named backsight: its tools would be named
	// as backsight's, and the pre-tool hook would inject its argument into
	// their calls.
	clash, err := vibeNameClash(dir)
	if err != nil {
		return res, blocked(err)
	}
	if clash != "" {
		return res, &output.Error{Code: output.NeedsUser,
			Message: "Mistral Vibe already has an MCP server named " + clash + " in " + filepath.Join(dir, "config.toml") +
				": its tools would take the mcp_backsight.* names, and backsight's pre-tool hook would inject the " + harness.VibeCallSessionArg +
				" argument into their calls. Rename or remove that server, then wire Mistral Vibe again",
			Actions: []output.Action{{Kind: "run_as_user", Cmd: "backsight doctor", Why: "its vibe-mcp-name check names the clashing server"}},
			Resume:  "backsight client install --vibe"}
	}

	// 3. The shim every generated file runs.
	shim, target, err := shimSteps(c, plan, before, add, did)
	if err != nil {
		return res, err
	}

	// 4. The plugin, generated in the Vibe home (0104 D2): the copy is the
	// whole registration, Vibe has no plugin command. Home is the
	// BACKSIGHT_HOME value this install resolved ("" for the default
	// home), written into mcp.json's env so the server reconstructs the
	// same directories (harness.Integration.Home).
	inst, err := vibe.Install(ctx, env, harness.Integration{Data: c.dirs.Data, Home: os.Getenv("BACKSIGHT_HOME"), Shim: shim, BinaryVersion: buildinfo.Version}, plan)
	for _, s := range inst.Steps {
		add(s.Name, did(s.Changed), s.Detail)
	}
	if err != nil {
		return res, vibeInstallError(err, plan)
	}

	// 5. The four approval keys, through the config editor (0104 D5).
	settings := vibe.Locate(env).Settings
	edit := claudecfg.Edit{Target: settings, Apply: vibecfg.SetApprovalKeys}
	if plan {
		fr, err := claudecfg.Plan([]claudecfg.Edit{edit})
		if err != nil {
			return res, editError(err)
		}
		add("approval keys", did(len(fr) > 0 && len(fr[0].Changes) > 0), settings)
		schedulerStep(ctx, true, add)
		bankStep(ctx, true, add)
		return res, nil
	}
	run, files, err := c.runner("client install --vibe").Apply([]claudecfg.Edit{edit})
	if err != nil {
		return res, partialError(err)
	}
	add("approval keys", did(len(files) > 0 && files[0].Written), strings.TrimSpace(settings+" "+run))

	// The Vibe home this install wired, from --vibe-home, the record or the
	// shell: every later command reads the recorded one. The hash of the
	// program behind the shim and the wiring time: doctor's checks read
	// them (block 8).
	shimSum, _ := fsutil.HashFile(shim) // "" when it cannot be read
	if err := state.Update(c.dirs, "client install", func(s *state.State) error {
		if s.ShimTarget != "" && s.ShimTarget != target {
			s.ClientFor(harnessid.ClaudeCode).ShimPrevious = s.ShimTarget
		}
		s.ShimTarget = target
		if err := vibe.RecordHome(s, profile); err != nil {
			return err
		}
		e := s.ClientFor(harnessid.Vibe)
		e.PluginVersion, e.ShimSHA256, e.WiredAt = inst.Version, shimSum, now().UTC()
		return nil
	}); err != nil {
		return res, partialError(err)
	}
	schedulerStep(ctx, false, add)
	bankStep(ctx, false, add)
	return res, nil
}

// vibeInstallError maps a Vibe install failure to its exit code, as
// installError does, but a Conflict that names the files the plugin
// directory holds offers to remove exactly those (10, with the action):
// nothing was written, and the user chooses. A Conflict that names none
// (a foreign plugin directory) stays blocked, its text saying how. A plan
// offers no action — it writes nothing — and stays blocked, as installError
// maps it.
func vibeInstallError(err error, plan bool) error {
	var ie *harness.InstallError
	if !plan && errors.As(err, &ie) && ie.Stage == harness.Conflict && len(ie.Files) > 0 {
		quoted := make([]string, 0, len(ie.Files))
		for _, f := range ie.Files {
			quoted = append(quoted, resumeQuote(f))
		}
		return &output.Error{Code: output.NeedsUser, Message: ie.Error(),
			Actions: []output.Action{{Kind: "run_as_user", Cmd: "rm -- " + strings.Join(quoted, " "),
				Why: "removes exactly the files named above, nothing else; then rerun backsight client install --vibe"}},
			Resume: "backsight client install --vibe"}
	}
	return installError(err, plan)
}

// removeVibe removes backsight from the Vibe home dir: the plugin directory
// (Vibe has no plugin command; a foreign directory stays), then, through
// the config editor (command names the run), the four [tools.backsight_*]
// approval keys (0104 D5). An edit config.toml holds in a form the narrow
// editor does not handle is left to the user: warnings say what to change
// by hand, and the removal goes on.
func removeVibe(ctx context.Context, d paths.Dirs, home, dir, command string) (detail string, warnings []string, err error) {
	env := harnessEnv(vibe, home, vibeProfile(home, dir))
	if err := vibe.Uninstall(ctx, env); err != nil {
		return "", nil, err
	}
	settings := vibe.Locate(env).Settings
	if _, err := os.Stat(settings); errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	}
	runner := claudecfg.Runner{PreImages: d.PreImagesDir(), Journal: d.JournalFile(), Command: command, Now: now}
	run, fr, err := runner.Apply([]claudecfg.Edit{{Target: settings, Apply: vibecfg.RemoveApprovalKeys}})
	switch {
	case errors.Is(err, codexcfg.ErrUnsupported):
		warnings = append(warnings, "backsight's approval keys stay in "+settings+": delete the [tools.backsight_*] tables by hand ("+err.Error()+")")
	case err != nil:
		return "", warnings, editError(err)
	case hasChanges(fr):
		detail = changedPaths(fr) + " (backup copies: run " + run + ")"
	}
	return detail, warnings, nil
}

// vibeRemovedDetail says what removeVibe did, edits the detail.
func vibeRemovedDetail(edits string) string {
	out := "plugin " + harness.VibePluginDir("<vibe home>") + " removed"
	if edits != "" {
		out += "; " + edits
	}
	return out
}

// vibeHomes are the Mistral Vibe homes (absolute) backsight wired: the one
// recorded, and those setup's record holds (an install it did not finish).
func vibeHomes(home string, st state.State, rec *setup.Record) []string {
	var out []string
	if dir, ok := vibeWired(home, st); ok {
		out = append(out, filepath.Clean(dir))
	}
	if rec != nil {
		for _, dir := range rec.Undo.VibeHomes {
			out = appendNew(out, filepath.Clean(dir))
		}
	}
	return out
}

// forgetVibeHome clears what the state and setup's record still hold for
// dir once removeVibe removed the wiring: the state entry, the queued
// backfill sessions of this home (nothing of it is read now, and the
// backfill's total says so), and the record's VibeHomes entry.
func forgetVibeHome(d paths.Dirs, home, dir, command string, rec *setup.Record) error {
	if err := forgetVibe(d, home, dir, command); err != nil {
		return err
	}
	if err := state.Update(d, command, func(s *state.State) error {
		if b := s.Backfill; b != nil {
			var keep []string
			for _, p := range b.Sessions {
				if !underDir(vibe.Locate(harness.Env{Home: home, Profile: vibeProfile(home, dir)}).Conversations, p) {
					keep = append(keep, p)
				}
			}
			b.Sessions, b.Total = keep, max(b.Total-(len(b.Sessions)-len(keep)), b.Done)
		}
		return nil
	}); err != nil {
		return err
	}
	if rec != nil && forgetVibeInRecord(rec, dir) {
		return rec.Save(d.SetupFile())
	}
	return nil
}

// forgetVibe clears the state's Vibe entry when it records dir.
func forgetVibe(d paths.Dirs, home, dir, command string) error {
	return state.Update(d, command, func(s *state.State) error {
		if wired, ok := vibeWired(home, *s); ok && filepath.Clean(wired) == filepath.Clean(dir) {
			delete(s.Clients, harnessid.Vibe)
		}
		return nil
	})
}

// forgetVibeInRecord drops dir from setup's record (its VibeHomes), so
// setup --undo does not remove it twice. Reports whether anything changed.
// The approval keys are not a config run here: removeVibe takes them out
// surgically, and no flow records a "client install --vibe" run in
// Undo.ConfigRuns (setup's vibe step does not wrap its subcommand in
// withRuns — review round 1, MINOR 1).
func forgetVibeInRecord(rec *setup.Record, dir string) bool {
	changed := false
	var homes []string
	for _, h := range rec.Undo.VibeHomes {
		if filepath.Clean(h) == dir {
			changed = true
			continue
		}
		homes = append(homes, h)
	}
	rec.Undo.VibeHomes = homes
	return changed
}

// clientUninstallVibe removes backsight from each Vibe home it wired (the
// one recorded, and one setup's unfinished run holds), or from --vibe-home:
// the plugin, the approval keys, then the record, so that no job reads that
// home's conversations again. Mistral Vibe alone is unwired; Claude Code,
// Codex and the server stay.
func clientUninstallVibe(ctx context.Context, flag string, plan bool) (clientUninstallResult, error) {
	res := clientUninstallResult{Plan: plan, Client: harnessid.Vibe, Steps: []undoAction{}}
	d, home, err := machine()
	if err != nil {
		return res, err
	}
	if !plan {
		l, _, err := state.Acquire(filepath.Join(d.LocksDir(), "client-install.lock"), "client uninstall")
		if err != nil {
			return res, &output.Error{Code: output.Blocked, Message: "a client install or uninstall is running"}
		}
		defer func() { _ = l.Release() }()
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		return res, blocked(err)
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		return res, blocked(err)
	}
	homes := vibeHomes(home, st, rec)
	if flag != "" {
		dir, err := vibe.ShellHome(home, flag, nil)
		if err != nil {
			return res, &output.Error{Code: output.Usage, Message: err.Error()}
		}
		homes = []string{filepath.Clean(dir)}
	}
	if len(homes) == 0 {
		res.Steps = append(res.Steps, undoAction{Name: "vibe", Status: "skipped", Detail: "Mistral Vibe is not wired on this machine"})
		return res, nil
	}
	for _, dir := range homes {
		name := "vibe " + dir
		if plan {
			res.Steps = append(res.Steps, undoAction{Name: name, Status: "planned", Detail: "the plugin and the [tools.backsight_*] approval keys removed; this Vibe home's conversations no longer read"})
			continue
		}
		detail, warnings, err := removeVibe(ctx, d, home, dir, "client uninstall")
		if err != nil {
			res.Steps = append(res.Steps, undoAction{Name: name, Status: "failed", Detail: errMessage(err)})
			var foreign harness.ForeignPluginError
			if errors.As(err, &foreign) {
				// No rerun can finish: the directory is not backsight's.
				// Say what unblocks instead of offering one (review round 1,
				// MINOR 2).
				return res, &output.Error{Code: output.Partial, Message: name + ": " + errMessage(err) + "; remove that directory by hand, then rerun"}
			}
			return res, &output.Error{Code: output.Partial, Message: name + ": " + errMessage(err) + " (rerun to finish)", Resume: "backsight client uninstall --vibe"}
		}
		res.Warnings = append(res.Warnings, warnings...)
		// The state entry, its queued past sessions and the setup record go
		// too: nothing of this home is read now.
		if err := forgetVibeHome(d, home, dir, "client uninstall", rec); err != nil {
			return res, partialError(err)
		}
		res.Steps = append(res.Steps, undoAction{Name: name, Status: "done", Detail: vibeRemovedDetail(detail)})
	}
	if !plan {
		res.NextSteps = append(res.NextSteps, "restart Mistral Vibe so it unloads backsight's plugin", "backsight client install --vibe wires Mistral Vibe again")
	}
	return res, nil
}
