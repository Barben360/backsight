package harness

import (
	"context"
	"fmt"
	"strings"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/state"
)

// Vibe's home and profile, detection and version, install, uninstall and
// drift: block 3 (https://github.com/Barben360/backsight/issues/505),
// 0104 D1 (home), D2 (delivery), D5 (approvals), D8 (minimum version).
// Detection and the minimum version are this block's (0104 D8); every
// other method here is a stub until block 3.

// VibeMinVersion is the oldest Mistral Vibe every fact of C15 was
// observed on (0104 D8); setup and doctor refuse an older one.
const VibeMinVersion = "3.2.9"

func (Vibe) MinVersion() string { return VibeMinVersion }

// ProfileVar is "": the Vibe home is resolved once (ShellHome) and
// recorded, never read from a shell afterwards, so the shared
// wiredProfile must find no variable to read (0104 D1).
func (Vibe) ProfileVar() string { return "" }

// Detect is `vibe --version` (0104 D8, this block): its output is one
// line "vibe <x.y.z>" (observed: the fixture model/version.txt prints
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

// IsDefaultProfile reports that profile is ~/.vibe. Block 3.
func (Vibe) IsDefaultProfile(home, profile string) bool { return false }

// Locate is where Vibe keeps its files for env's profile: the home
// itself, config.toml as settings, logs/session as the conversation
// store (C15 §8, §9). Block 3; the zero Location until then.
func (Vibe) Locate(env Env) Location { return Location{} }

// Install generates the native plugin in <vibe home>/plugins/backsight/
// (manifest plugin.json, ai.mistral.vibe/hooks.toml, mcp.json, skills —
// 0104 D2) and writes the [tools.backsight_*] approval keys (0104 D5).
// Block 3.
func (Vibe) Install(ctx context.Context, env Env, in Integration, plan bool) (InstallResult, error) {
	return InstallResult{}, vibeNotYet("install")
}

// Uninstall removes the plugin and the approval keys (0104 D2, D5).
// Block 3.
func (Vibe) Uninstall(ctx context.Context, env Env) error { return vibeNotYet("uninstall") }

// Installed reports whether the plugin is registered in env's profile.
// Block 3.
func (Vibe) Installed(ctx context.Context, env Env) (bool, error) {
	return false, vibeNotYet("install check")
}

// Drift lists what no longer matches the install (0104 D2). Block 3;
// until then it reports nothing, and nothing asks it (Vibe is off).
func (Vibe) Drift(env Env, rec Recorded, cfg *config.Config) []string { return nil }

// HookCommand is the hook handler's command string for backsight's event:
// the shim quoted for sh, then HookArgs(event) (vibe.go's contract); Vibe
// runs handlers as `sh -c` in the session cwd (C15 §3). Windows is to
// confirm. Block 3.
func (Vibe) HookCommand(shim, event string, windows bool) (string, error) {
	return "", vibeNotYet("hook command")
}

// ShellHome is the Vibe home setup and client install resolve, once:
// flag when set (--vibe-home), else $VIBE_HOME when set and non-empty,
// else ~/.vibe (0104 D1). Block 3.
func (Vibe) ShellHome(home, flag string, getenv func(string) string) (string, error) {
	return "", vibeNotYet("home")
}

// RecordHome records vibeHome in s's Vibe entry,
// s.ClientFor(harnessid.Vibe).Profile, "" for ~/.vibe; client install is
// its only caller. Block 3.
func (Vibe) RecordHome(s *state.State, vibeHome string) error { return vibeNotYet("home") }

// RecordedHome is the Vibe home client install recorded,
// st.ProfileOf(harnessid.Vibe) ("" for ~/.vibe): what every command
// after install acts on. Block 3.
func (Vibe) RecordedHome(st state.State) (string, error) { return "", vibeNotYet("home") }
