package scripts

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

// make's targets run go with JOBS CPUs (default 4): go test -race ./...
// otherwise runs a package per core, each on every core, and a 24-core
// workstation's load passed 100. The probe is a rule added on the command
// line: its recipe prints the GOMAXPROCS every recipe of the Makefile sees.
func makeOut(t *testing.T, env []string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make missing")
	}
	if slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--eval=") }) {
		testtool.SkipMacOS(t, "its make (3.81) has no --eval, which the probes need")
	}
	cmd := exec.Command("make", append([]string{"--no-print-directory", "-C", ".."}, args...)...)
	cmd.Env = callerEnvWithout(os.Environ())
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// callerEnvWithout drops what would skew the cases: the caller's own JOBS or
// GOMAXPROCS, and the flags of a make that runs the tests (make check JOBS=2
// passes JOBS=2 to its sub-makes through MAKEFLAGS).
func callerEnvWithout(environ []string) []string {
	var env []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "JOBS", "GOMAXPROCS", "MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES":
		default:
			env = append(env, kv)
		}
	}
	return env
}

const probe = `--eval=probe: ; @echo "$$GOMAXPROCS"`

func TestMakeRunsGoOnFourCPUsByDefault(t *testing.T) {
	if got := makeOut(t, nil, probe, "probe"); got != "4" {
		t.Errorf("recipes see GOMAXPROCS=%q, want 4", got)
	}
}

func TestMakeJobsSetsTheCPUs(t *testing.T) {
	if got := makeOut(t, nil, probe, "probe", "JOBS=2"); got != "2" {
		t.Errorf("make JOBS=2: recipes see GOMAXPROCS=%q, want 2", got)
	}
	if got := makeOut(t, []string{"JOBS=3"}, probe, "probe"); got != "3" {
		t.Errorf("JOBS=3 in the environment: recipes see GOMAXPROCS=%q, want 3", got)
	}
}

// A GOMAXPROCS of the caller's (a shell profile's) does not lift the cap:
// JOBS is the one knob.
func TestMakeCapOverridesTheCallersGOMAXPROCS(t *testing.T) {
	if got := makeOut(t, []string{"GOMAXPROCS=24"}, probe, "probe"); got != "4" {
		t.Errorf("GOMAXPROCS=24 in the environment: recipes see %q, want 4", got)
	}
}

// golangci-lint sizes itself by the machine's cores, not by GOMAXPROCS.
func TestMakeLintRunsOnJobsCPUs(t *testing.T) {
	if got := makeOut(t, nil, "-n", "lint"); !strings.Contains(got, "golangci-lint run --concurrency 4 ") {
		t.Errorf("make -n lint: no --concurrency 4:\n%s", got)
	}
	if got := makeOut(t, nil, "-n", "lint", "JOBS=2"); !strings.Contains(got, "--concurrency 2 ") {
		t.Errorf("make -n lint JOBS=2: no --concurrency 2:\n%s", got)
	}
}

// make check JOBS=2 hands JOBS to every make under it through MAKEFLAGS: the
// tests' own make must not inherit it, or it overrides what each case sets.
func TestMakeIgnoresTheCallingMakesFlags(t *testing.T) {
	t.Setenv("MAKEFLAGS", " -- JOBS=2")
	t.Setenv("MFLAGS", "")
	t.Setenv("MAKELEVEL", "1")
	if got := makeOut(t, nil, probe, "probe"); got != "4" {
		t.Errorf("under make check JOBS=2: recipes see GOMAXPROCS=%q, want 4", got)
	}
	if got := makeOut(t, []string{"JOBS=3"}, probe, "probe"); got != "3" {
		t.Errorf("under make check JOBS=2, JOBS=3 in the environment: recipes see GOMAXPROCS=%q, want 3", got)
	}
}
