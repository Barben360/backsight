package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/testtool"
)

// A PC may run Mistral Vibe alongside Claude Code and Codex: the restart a
// session open across connect needs names the tools wired here, and leaves
// out one setup already asked to restart.
func TestOpenSessionStepsNameVibeWired(t *testing.T) {
	home := isolate(t)
	d := pathsOf(home)
	vibeDir := filepath.Join(home, ".vibe")
	wire := func(claude, codexOn, vibeOn bool) {
		t.Helper()
		if err := state.Update(d, "test", func(s *state.State) error {
			s.PluginVersion = ""
			if claude {
				s.PluginVersion = "1.0.0"
			}
			c := s.ClientFor(harnessid.Codex)
			c.PluginVersion = ""
			if codexOn {
				c.PluginVersion = "1.0.0+abc"
			}
			v := s.ClientFor(harnessid.Vibe)
			v.PluginVersion, v.Profile = "", vibeDir
			if vibeOn {
				v.PluginVersion = "3.2.9+abc"
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name                string
		claude, codex, vibe bool
		setupSaid           []string
		want, notWant       []string
	}{
		{"Vibe alone", false, false, true, nil, []string{"restart Mistral Vibe:"}, []string{"Claude", "Codex", "/reload-plugins"}},
		{"Claude Code and Vibe", true, false, true, nil, []string{"restart Claude Code (or run /reload-plugins) and Mistral Vibe:"}, []string{"Codex"}},
		{"Codex and Vibe", false, true, true, nil, []string{"restart Codex and Mistral Vibe:"}, []string{"Claude"}},
		{"all three", true, true, true, nil, []string{"restart Claude Code (or run /reload-plugins), Codex and Mistral Vibe:"}, nil},
		{"Vibe alone, setup restarts it", false, false, true, []string{vibeRestartStep}, nil, nil},
		{"all three, setup restarts Vibe", true, true, true, []string{vibeRestartStep}, []string{"restart Claude Code (or run /reload-plugins) and Codex:"}, []string{"Mistral Vibe"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wire(c.claude, c.codex, c.vibe)
			got := openSessionSteps(d, home, c.setupSaid)
			if c.want == nil {
				if len(got) != 0 {
					t.Fatalf("steps %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], "memory tools keep the old server") {
				t.Fatalf("steps %q, want one open-session step", got)
			}
			for _, w := range c.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("step %q lacks %q", got[0], w)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(got[0], w) {
					t.Errorf("step %q names %q", got[0], w)
				}
			}
		})
	}
}

// The ssh install from a Vibe PC: --vibe-home goes with it, setup wires
// Vibe in that home, and the record holds it for the undo.
func TestSSHInstallFromAVibePC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, src, _ := sshMachine(t, "100.101.1.2")
	old := subcommand
	subcommand = func(ctx context.Context, args ...string) subResult {
		if len(args) > 1 && args[0] == "client" && args[1] == "install" {
			return runSubcommand(ctx, args...)
		}
		return old(ctx, args...)
	}
	t.Cleanup(func() { subcommand = old })
	withVibeRunner(t, "3.2.9")
	dir := filepath.Join(home, "elsewhere", "vibe")
	_ = os.MkdirAll(dir, 0o700)
	code, out, errOut := run(t, sshInstallArgs(src, "--answer", "tools=vibe", "--answer", "backfill=no",
		"--vibe-home", dir, "--json")...)
	env := parseSSHInstall(t, out)
	if code != output.OK || env.Data.Connect == nil || env.Data.Connect.Setup == nil {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	by := stepsByName(env.Data.Connect.Setup.Steps)
	if by["vibe"].Status != "done" || by["client"].Status != "skipped" {
		t.Errorf("setup steps: vibe %+v, client %+v", by["vibe"], by["client"])
	}
	if rec, _ := setup.Load(pathsOf(home).SetupFile()); rec == nil || !slices.Equal(rec.Undo.VibeHomes, []string{dir}) {
		t.Errorf("setup record %+v, want Vibe wired in %s", rec, dir)
	}
	if !slices.ContainsFunc(env.Data.Connect.Setup.NextSteps, func(s string) bool { return s == vibeRestartStep }) {
		t.Errorf("next steps %v, want the Vibe restart", env.Data.Connect.Setup.NextSteps)
	}
}

// --vibe-home goes with --ssh: alone, or with --print-commands (which runs
// nothing here), it is refused; this PC's Vibe answers go on the printed
// connect line.
func TestVibeHomeGoesWithSSH(t *testing.T) {
	isolate(t)
	if code, _, errOut := run(t, "server", "install", "--vibe-home", "/c"); code != output.Usage || !strings.Contains(errOut, "--ssh") {
		t.Errorf("--vibe-home alone: exit %d: %s", code, errOut)
	}
	setBuild(t, "9.9.9", "abc1234")
	if code, out, errOut := run(t, "server", "install", "--print-commands", "--vibe-home", "/c"); code != output.Usage || !strings.Contains(errOut, "go with --ssh") || strings.Contains(out, "backsight setup") {
		t.Errorf("--print-commands --vibe-home: exit %d\n%s%s", code, out, errOut)
	}
	code, out, errOut := run(t, "server", "install", "--print-commands", "--private", "100.101.1.2", "--answer", "tools=vibe", "--answer", "backfill=no")
	if code != output.OK || !strings.Contains(out, "\nbacksight connect --token-file backsight-token --answer tools=vibe --answer backfill=no\n") {
		t.Errorf("exit %d, want the Vibe answers on the connect line\n%s%s", code, out, errOut)
	}
}

// The ssh install's resume line keeps --vibe-home, a path with a space
// whole: pasted in sh, backsight gets it as one argument.
func TestSSHInstallResumeKeepsTheVibeHome(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: a POSIX sh round trip (PowerShell's is in resume_quote_windows_test.go)")
	dir := filepath.Join(t.TempDir(), "my vibe")
	cmd := sshInstallFlags{target: "u@h", configDir: "/c", vibeHome: dir}.command()
	out, err := exec.Command("sh", "-c", `backsight() { for a in "$@"; do printf '%s\n' "$a"; done; }; `+cmd).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
	args := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	i := slices.Index(args, "--vibe-home")
	if i < 0 || i+1 >= len(args) || args[i+1] != dir {
		t.Errorf("%s\ngave %q, want --vibe-home %q", cmd, args, dir)
	}
}
