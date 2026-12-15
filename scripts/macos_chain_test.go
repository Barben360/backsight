package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

// macosGuard runs macos-chain.sh's mc_guard alone with a stand-in uname
// and the given HOME and environment.
func macosGuard(t *testing.T, system, machine, home string, env ...string) (string, error) {
	t.Helper()
	src, err := os.ReadFile("macos-chain.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(testtool.Bash(t), "-c", string(src)+"\nuname() { case $1 in -s) echo "+system+" ;; -m) echo "+machine+" ;; esac; }\nmc_guard", "sourced")
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + home}, env...)
	b, err := cmd.CombinedOutput()
	return string(b), err
}

// The macOS chain installs into the user's real home and uninstalls after:
// it runs on a throwaway Mac only, never over a live install.
func TestMacOSChainRefusesALiveMachine(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	if out, err := macosGuard(t, "Darwin", "arm64", t.TempDir(), "CI=true"); err != nil {
		t.Fatalf("a throwaway Mac is refused: %v\n%s", err, out)
	}
	if out, err := macosGuard(t, "Darwin", "arm64", t.TempDir(), "MACOS_CHAIN_REAL_HOME=1"); err != nil {
		t.Fatalf("a Mac whose user consents is refused: %v\n%s", err, out)
	}
	withData, withCommand := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(withData, "Library", "Application Support", "backsight"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(withCommand, ".local", "bin", "backsight"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		system, machine, home, env, says string
	}{
		"Linux":            {"Linux", "x86_64", t.TempDir(), "CI=true", "Apple silicon only"},
		"an Intel Mac":     {"Darwin", "x86_64", t.TempDir(), "CI=true", "Apple silicon only"},
		"off CI":           {"Darwin", "arm64", t.TempDir(), "X=", "MACOS_CHAIN_REAL_HOME=1"},
		"a live install":   {"Darwin", "arm64", withData, "CI=true", "already installed"},
		"its command":      {"Darwin", "arm64", withCommand, "CI=true", "already installed"},
		"consent, but one": {"Darwin", "arm64", withData, "MACOS_CHAIN_REAL_HOME=1", "already installed"},
	} {
		if out, err := macosGuard(t, c.system, c.machine, c.home, c.env); err == nil || !strings.Contains(out, c.says) {
			t.Errorf("%s: %v, %q; want a refusal saying %q", name, err, out, c.says)
		}
	}
}

// Every leg the chain lists is a function it defines, and every leg
// defined is listed: one dropped from the list would go unproved.
func TestMacOSChainRunsEveryLeg(t *testing.T) {
	src, err := os.ReadFile("macos-chain.sh")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^MC_LEGS="([a-z ]+)"$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("macos-chain.sh has no MC_LEGS list")
	}
	listed := strings.Fields(string(m[1]))
	var defined []string
	for _, f := range regexp.MustCompile(`(?m)^mc_leg_([a-z]+)\(\) \{$`).FindAllSubmatch(src, -1) {
		defined = append(defined, string(f[1]))
	}
	if strings.Join(listed, " ") != strings.Join(defined, " ") || len(listed) < 5 {
		t.Errorf("legs listed %v, defined in order %v", listed, defined)
	}
}
