package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

// replay-bank-texts.sh starts a scratch stack that spends on a real model:
// every bad invocation is refused (exit 2) before anything is created,
// the machine's own Compose project and live ports included.
func TestReplayBankTextsRefusesBadInvocations(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	root, _ := filepath.Abs("..")
	dir := t.TempDir()
	bodies := filepath.Join(dir, "bodies")
	_ = os.MkdirAll(bodies, 0o700)
	bin := filepath.Join(dir, "backsight")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700)
	notExec := filepath.Join(dir, "plain")
	_ = os.WriteFile(notExec, []byte("x"), 0o600)
	existing := filepath.Join(dir, "existing")
	_ = os.MkdirAll(existing, 0o700)
	work := filepath.Join(dir, "work")
	llm := []string{"REPLAY_LLM_PROVIDER=mock", "REPLAY_LLM_MODEL=mock-model"}
	for _, c := range []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"no arm", llm, []string{work, bodies}, "Usage"},
		{"work dir exists", llm, []string{existing, bodies, "a=" + bin}, "exists"},
		{"no bodies dir", llm, []string{work, filepath.Join(dir, "none"), "a=" + bin}, "no bodies dir"},
		{"no model", nil, []string{work, bodies, "a=" + bin}, "REPLAY_LLM_PROVIDER"},
		{"own install's project", append([]string{"REPLAY_PROJECT=backsight"}, llm...), []string{work, bodies, "a=" + bin}, "own install"},
		{"live port", append([]string{"REPLAY_PORT=8888"}, llm...), []string{work, bodies, "a=" + bin}, "live install"},
		{"live UI port", append([]string{"REPLAY_PORT=9999"}, llm...), []string{work, bodies, "a=" + bin}, "live install"},
		{"UI port landing on the live API port", append([]string{"REPLAY_PORT=7777"}, llm...), []string{work, bodies, "a=" + bin}, "port 8888 belongs to a live install"},
		{"arm without a binary", llm, []string{work, bodies, "a"}, "want <name>=<binary>"},
		{"arm binary not executable", llm, []string{work, bodies, "a=" + notExec}, "not an executable"},
	} {
		cmd := exec.Command("bash", append([]string{filepath.Join(root, "scripts", "replay-bank-texts.sh")}, c.args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "REPLAY_") && !strings.HasPrefix(kv, "BACKSIGHT_CI_SLOT=") && !strings.HasPrefix(kv, "CI=") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, c.env...)
		cmd.Stdin = strings.NewReader("not-a-key")
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), c.want) {
			t.Errorf("%s: %v, want exit 2 with %q:\n%s", c.name, err, c.want, out)
		}
		if _, err := os.Stat(work); err == nil {
			t.Fatalf("%s: the work dir was created", c.name)
		}
	}
}
