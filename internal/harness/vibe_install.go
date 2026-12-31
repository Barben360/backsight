package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// Vibe's home and profile, detection and version, install, uninstall and
// drift: block 3 (https://github.com/Barben360/backsight/issues/505),
// 0104 D1 (home), D2 (delivery), D5 (approvals), D8 (minimum version).
// The generated tree is vibe_plugin.go's; the config.toml keys are
// internal/vibecfg's, applied by the caller through the config editor (as
// Codex's are), never written behind Vibe's back.

const (
	// VibeMinVersion is the oldest Mistral Vibe every Unix fact of C15 was
	// observed on (0104 D8); setup and doctor refuse an older one.
	VibeMinVersion = "3.2.9"
	// VibeMinVersionWindows is the oldest Mistral Vibe the Windows plugin
	// was verified on: its CreateProcess wrapper and Git Bash hook-shell
	// auto-detection were checked on 3.2.10, not on 3.2.9.
	VibeMinVersionWindows = "3.2.10"
)

// vibeHomeVar moves Vibe's home; unlike Codex, Vibe creates it at its
// first run, so a named home need not exist yet.
const vibeHomeVar = "VIBE_HOME"

// MinVersionFor is the oldest Mistral Vibe backsight verified on goos.
func (Vibe) MinVersionFor(goos string) string {
	if goos == "windows" {
		return VibeMinVersionWindows
	}
	return VibeMinVersion
}

// MinVersion is the minimum for the host runtime; setup and doctor use it.
func (Vibe) MinVersion() string { return Vibe{}.MinVersionFor(runtime.GOOS) }

// ProfileVar is "": the Vibe home is resolved once (ShellHome) and
// recorded, never read from a shell afterwards, so the shared
// wiredProfile must find no variable to read (0104 D1).
func (Vibe) ProfileVar() string { return "" }

// Detect is `vibe --version` (0104 D8): its output is one line
// "vibe <x.y.z>" (observed: the fixture model/version.txt prints
// "vibe 3.2.9"); the version is the second word of the line that names
// vibe. Block 3's callers (setup, doctor) refuse an older one against
// MinVersion.
func (Vibe) Detect(ctx context.Context, env Env) (string, error) {
	if env.Run == nil {
		return "", MissingError{Command: "vibe"}
	}
	out, err := env.Run(ctx, nil, "--version")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "vibe" {
			return f[1], nil
		}
	}
	return "", fmt.Errorf("vibe --version: unexpected output %q (want \"vibe <x.y.z>\")", strings.TrimSpace(string(out)))
}

// IsDefaultProfile reports that profile ("" included) is ~/.vibe, also
// when named another way (a symlink; on Windows another case).
func (Vibe) IsDefaultProfile(home, profile string) bool {
	if profile == "" {
		return true
	}
	def := filepath.Join(home, ".vibe")
	a, errA := os.Stat(profile)
	b, errB := os.Stat(def)
	if errA == nil && errB == nil {
		return os.SameFile(a, b)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(profile), def)
	}
	return filepath.Clean(profile) == def
}

// Locate is Vibe's files for env's profile: the home itself, config.toml
// as settings, logs/session as the conversation store (C15 §8, §9), ""
// being ~/.vibe.
func (Vibe) Locate(env Env) Location {
	dir := env.Profile
	if dir == "" {
		dir = filepath.Join(env.Home, ".vibe")
	}
	return Location{Dir: dir, Settings: filepath.Join(dir, "config.toml"), Conversations: filepath.Join(dir, "logs", "session")}
}

// Install generates the native plugin in <vibe home>/plugins/backsight/
// (manifest plugin.json, mcp.json with its wrapper, ai.mistral.vibe/hooks.toml,
// skills — 0104 D2). Vibe has no plugin command: the copy is the whole
// registration, and Vibe discovers the plugin by scanning the directory.
// The [tools.backsight_*] approval keys (0104 D5) are the caller's, through
// the config editor (vibecfg.SetApprovalKeys), as Codex's config edits are.
// A plugin directory that is not backsight's generated one is the user's:
// refused (Conflict), never overwritten — writeTree replaces the whole
// directory. So is a file inside backsight's own directory that this
// generation did not produce (a user's file, or one an older generation
// left): refused and named, never deleted silently.
//
// A plan writes nothing and reports the steps. On Windows the wrapper is a
// copy of the shim binary, which a first install's plan cannot read (the
// shim step of the same run has not installed it yet): only with no existing
// tree does the plan tolerate that (vibeTreeRead), since it writes nothing
// and has nothing to compare; an existing tree and every real install still
// refuse without the binary.
func (Vibe) Install(ctx context.Context, env Env, in Integration, plan bool) (InstallResult, error) {
	var res InstallResult
	dir := VibePluginDir(Vibe{}.Locate(env).Dir)
	have, err := vibeReadTree(dir)
	if err != nil {
		return res, &InstallError{Stage: Prepared, Err: err}
	}
	want, err := vibeTreeRead(in.Shim, in.BinaryVersion, in.Home, Vibe{}.Skills(in.Shim), plan, len(have) > 0)
	if err != nil {
		return res, &InstallError{Stage: Prepared, Err: err}
	}
	res.Version = VibeVersion(in.BinaryVersion, in.Shim)
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 && !vibeOurs(dir) {
		return res, &InstallError{Stage: Conflict, Err: fmt.Errorf("%s holds a plugin that backsight did not generate: move it away, or give backsight its own Vibe home (--vibe-home)", dir)}
	}
	if extra := vibeExtra(have, want); len(extra) > 0 {
		abs := make([]string, 0, len(extra))
		for _, p := range extra {
			abs = append(abs, filepath.Join(dir, filepath.FromSlash(p)))
		}
		return res, &InstallError{Stage: Conflict, Files: abs, Err: fmt.Errorf("%s holds files this generation did not produce (%s): move them away, or remove them if an older backsight left them", dir, strings.Join(extra, ", "))}
	}
	// The wrapper runs as a program (mcp.json's command): on Unix its exec
	// bit is part of the install, and a restore or a sync can drop it while
	// the contents stay identical — the byte compare cannot see that, so the
	// bit is checked and kept separately. Windows enforces no exec bits (Go
	// synthesizes the mode from the file extension, so a script name never
	// shows one) and its wrapper is a binary the OS runs directly, so the bit
	// is neither checked nor kept there.
	execBit := vibeGOOS != "windows" && runtime.GOOS != "windows"
	wrapperPath := filepath.Join(dir, vibeWrapperName())
	bitOK := true // no exec-bit concern where the filesystem enforces none
	if execBit {
		bitOK = false
		if fi, err := os.Stat(wrapperPath); err == nil {
			bitOK = fi.Mode()&0o100 != 0
		}
	}
	changed := vibeChanged(have, want)
	if !plan {
		if changed {
			if err := writeTree(dir, want); err != nil {
				return res, &InstallError{Stage: Prepared, Err: err}
			}
		}
		// Chmod when the tree was rewritten (writeTree writes 0644) or
		// the bit was lost: a re-install repairs it even when the
		// contents did not change (a restore or a sync can drop it),
		// and an unchanged, executable tree pays no syscall.
		if execBit && (changed || !bitOK) {
			if err := os.Chmod(wrapperPath, 0o755); err != nil {
				return res, &InstallError{Stage: Generated, Err: err}
			}
		}
	}
	res.Steps = append(res.Steps, Step{Name: "plugin", Detail: dir + " (version " + res.Version + ")", Changed: changed || !bitOK})
	return res, nil
}

// vibeExtra are the paths have holds that want does not, sorted: files a
// generation did not produce.
func vibeExtra(have, want map[string][]byte) []string {
	var out []string
	for p := range have {
		if _, ok := want[p]; !ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// ForeignPluginError is Uninstall's refusal of a plugin directory that is
// not backsight's generated one (vibeOurs false): the user's own plugin
// lives there, and no rerun of an uninstall can remove it — the caller
// words the hand-removal that unblocks instead of offering a rerun.
type ForeignPluginError struct{ Dir string }

func (e ForeignPluginError) Error() string {
	return e.Dir + " holds a plugin that backsight did not generate: leaving it"
}

// Uninstall removes the plugin directory when it is backsight's generated
// one (0104 D2); a foreign plugin there stays (ForeignPluginError). The
// [tools.backsight_*] keys are removed by the caller, through the config
// editor (vibecfg.RemoveApprovalKeys), as Codex's [hooks.state] tables are.
// Vibe's own plugin-data directory is Vibe's file and stays.
func (Vibe) Uninstall(ctx context.Context, env Env) error {
	dir := VibePluginDir(Vibe{}.Locate(env).Dir)
	if _, err := os.Stat(dir); err != nil {
		return nil // nothing there
	}
	if !vibeOurs(dir) {
		return ForeignPluginError{Dir: dir}
	}
	return os.RemoveAll(dir)
}

// Installed reports whether backsight's generated plugin is in env's
// profile (read only): Vibe has no plugin list command to ask.
func (Vibe) Installed(ctx context.Context, env Env) (bool, error) {
	return vibeOurs(VibePluginDir(Vibe{}.Locate(env).Dir)), nil
}

// Drift lists what no longer matches the install (0104 D2, D5): the plugin
// version for this binary, the generated files (extra ones named), the
// wrapper's exec bit (Unix; Windows enforces none), the shim's target, and
// the [tools.backsight_*] approval keys Vibe's config.toml no longer holds.
// The shim is reconstructed as rec.Data/bin/ShimName, the Integration
// contract every caller satisfies (as Codex's Drift does). cfg is backsight's
// own config, whose switches wire nothing for Vibe yet (as for Codex). Cheap:
// a few small files and a link.
func (Vibe) Drift(env Env, rec Recorded, cfg *config.Config) []string {
	if rec.Version == "" {
		return nil // never installed: nothing to compare
	}
	var out []string
	home := Vibe{}.Locate(env).Dir
	dir := VibePluginDir(home)
	shim := filepath.Join(rec.Data, "bin", plugin.ShimName(vibeGOOS))
	if want := VibeVersion(rec.BinaryVersion, shim); want != rec.Version {
		out = append(out, "Vibe plugin "+rec.Version+" is not this binary's ("+want+")")
	} else if want, err := vibeTreeRead(shim, rec.BinaryVersion, rec.Home, Vibe{}.Skills(shim), false, true); err == nil {
		have, _ := vibeReadTree(dir)
		if vibeChanged(have, want) {
			msg := "the Vibe plugin files in " + dir + " are not this binary's"
			if extra := vibeExtra(have, want); len(extra) > 0 {
				msg += " (not produced by this generation: " + strings.Join(extra, ", ") + ")"
			}
			out = append(out, msg)
		}
		// The exec bit is invisible to the byte compare: a wrapper that
		// lost it fails to start with no other signal. Windows enforces
		// no exec bits and its wrapper is a binary the OS runs directly,
		// so the bit is neither checked nor kept there (Install's rule);
		// an unreadable shim skips the whole comparison, and the shim
		// check below reports it missing.
		if vibeGOOS != "windows" && runtime.GOOS != "windows" {
			if fi, err := os.Stat(filepath.Join(dir, vibeWrapperName())); err == nil && fi.Mode()&0o100 == 0 {
				out = append(out, "the Vibe plugin's wrapper "+filepath.Join(dir, vibeWrapperName())+" is not executable")
			}
		}
	}
	switch target, err := filepath.EvalSymlinks(shim); {
	case err != nil:
		out = append(out, "shim "+shim+" missing")
	case rec.ShimTarget == "", vibeGOOS == "windows":
	default:
		want, werr := filepath.EvalSymlinks(rec.ShimTarget)
		if werr != nil || target != want {
			out = append(out, "shim points to "+target+", not "+rec.ShimTarget)
		}
	}
	// The approval keys live in Vibe's config.toml, read here; an
	// unreadable or invalid file claims nothing (nothing is claimed then).
	if raw, err := os.ReadFile(filepath.Join(home, "config.toml")); err == nil {
		if missing, err := vibecfg.ApprovalKeysMissing(raw); err == nil && len(missing) > 0 {
			out = append(out, fmt.Sprintf("Vibe's config.toml lacks %d of the %d [tools.backsight_*] approval keys", len(missing), len(vibecfg.ApprovalKeys)))
		}
	}
	return out
}

// HookCommand is the hook handler's command string for backsight's event:
// the shim quoted for sh, then HookArgs(event) (vibe.go's contract); Vibe
// runs handlers as `sh -c` in the session cwd (C15 §3). Windows takes the
// sh form too: Vibe runs hook commands through the shell it auto-detects
// (host_command_environment_mode): git_bash when a bash.exe is discoverable,
// so bash.exe -c runs the command — and bash runs a forward-slash path to
// the .exe directly (verified on the Windows VM).
// The shim is therefore quoted for sh with forward slashes, never for cmd.
// The slash conversion is strings.ReplaceAll, not filepath.ToSlash, which
// is the host's: a Windows path generated on a Unix host (vibeGOOS is
// test-overridden) must convert there too, as plugin.skillShim does.
func (c Vibe) HookCommand(shim, event string, windows bool) (string, error) {
	if windows {
		shim = strings.ReplaceAll(shim, `\`, "/")
	}
	return QuoteSh(shim) + " " + strings.Join(c.HookArgs(event), " "), nil
}

// ShellHome is the Vibe home setup and client install resolve, once:
// flag when set (--vibe-home), else $VIBE_HOME when set and non-empty,
// else ~/.vibe (0104 D1), as an absolute path. Unlike Codex, Vibe creates
// its home at its first run: a named home need not exist yet, only not be
// a file.
func (Vibe) ShellHome(home, flag string, getenv func(string) string) (string, error) {
	p, from := flag, "--vibe-home"
	if p == "" && getenv != nil {
		p, from = getenv(vibeHomeVar), vibeHomeVar
	}
	if p == "" {
		if home == "" {
			return "", errors.New("no home directory to find ~/.vibe in")
		}
		return filepath.Join(home, ".vibe"), nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(abs); err == nil && !fi.IsDir() {
		return "", fmt.Errorf("%s names %s, which is not a directory", from, abs)
	}
	return abs, nil
}

// RecordHome records vibeHome in s's Vibe entry,
// s.ClientFor(harnessid.Vibe).Profile: "" for ~/.vibe, any other must be
// absolute (the caller resolved it with ShellHome). The caller translates
// the default home to "" (via IsDefaultProfile) before recording:
// ShellHome returns the absolute ~/.vibe, and recording it as-is would
// pin a path that a moved home directory invalidates.
func (Vibe) RecordHome(s *state.State, vibeHome string) error {
	if vibeHome != "" && !filepath.IsAbs(vibeHome) {
		return fmt.Errorf("the Vibe home %q is not absolute", vibeHome)
	}
	s.ClientFor(harnessid.Vibe).Profile = vibeHome
	return nil
}

// RecordedHome is the Vibe home client install recorded,
// st.ProfileOf(harnessid.Vibe) ("" for ~/.vibe): what every command
// after install acts on.
func (Vibe) RecordedHome(st state.State) (string, error) {
	return st.ProfileOf(harnessid.Vibe), nil
}
