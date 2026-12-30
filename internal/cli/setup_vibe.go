package cli

import (
	"context"
	"encoding/json"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
)

// Setup's Mistral Vibe part (block 9, https://github.com/Barben360/backsight/issues/511;
// 0104 D1 home, D2 delivery): it detects Vibe in the home setup acts on,
// so the tools question offers it, and wires it when the answer picks it.
// Codex's part is setup_codex.go's; what differs is named in each function.

// detectVibe finds Mistral Vibe in the home setup acts on (--vibe-home,
// the one recorded, the shell's): there, the tools question offers it. A
// missing vibe, or a home that is not there, leaves the other tools alone;
// a --vibe-home that is not there is refused. Never offered on Windows
// (0104 D2: the plugin's Windows form is not ruled).
func (s *setupEnv) detectVibe(ctx context.Context) error {
	if setupGOOS == "windows" {
		if s.f.vibeHome != "" {
			return &output.Error{Code: output.Usage, Message: "--vibe-home is not offered on Windows yet: the plugin's Windows form is not ruled"}
		}
		return nil
	}
	dir, err := vibeHomeFor(s.dirs, s.home, s.f.vibeHome)
	if err != nil {
		if s.f.vibeHome != "" {
			return err
		}
		return nil
	}
	env := harnessEnv(vibe, s.home, vibeProfile(s.home, dir))
	if _, err := vibe.Detect(ctx, env); err != nil {
		if s.f.vibeHome != "" {
			return needsVibe("--vibe-home names a Mistral Vibe home, but the vibe command is missing or failed: " + err.Error())
		}
		return nil
	}
	s.vibeDir = dir
	return nil
}

// vibeArgs are a Mistral Vibe command's args, with --vibe-home when setup
// was given one.
func (s *setupEnv) vibeArgs(args ...string) []string {
	if s.f.vibeHome != "" {
		args = append(args, "--vibe-home", s.f.vibeHome)
	}
	return args
}

// vibeInstallStep is setup's Mistral Vibe wiring step: client install --vibe
// in the home setup acts on, after Claude Code's retention, where Codex's
// install sits too. Undo removes the plugin only from a home it was not in
// before.
func (s *setupEnv) vibeInstallStep() setupStep {
	return setupStep{"vibe", 10, func(ctx context.Context, r *setup.Record) (setup.Step, error) {
		env := harnessEnv(vibe, s.home, vibeProfile(s.home, s.vibeDir))
		if there, err := vibe.Installed(ctx, env); err != nil || !there {
			r.Undo.VibeHomes = appendNew(r.Undo.VibeHomes, s.vibeDir)
			s.persist(r)
		}
		out := subcommand(ctx, s.vibeArgs("client", "install", "--vibe")...)
		if out.Err != nil {
			return setup.Step{}, out.Err
		}
		var cr clientInstallResult
		_ = json.Unmarshal(out.Data, &cr)
		for _, st := range cr.Steps {
			s.vibeAdded = s.vibeAdded || (st.Name == "plugin" && st.Status == "done")
		}
		return setup.Step{Name: "vibe", Status: "done", Detail: "plugin backsight in " + cr.Profile}, nil
	}}
}
