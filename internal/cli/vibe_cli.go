package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/harness"
)

// vibeRunner runs the vibe command for the Vibe adapter (through
// toolRunner); tests replace it.
var vibeRunner claudeCLI = vibeCLI{}

var errVibeMissing error = harness.MissingError{Command: "vibe"}

// vibeCLI runs vibe from PATH, with the shell's VIBE_HOME dropped and
// the home the caller names instead: a shell set to another Vibe home
// never redirects a call meant for the recorded one (0104 D1), as
// codexEnviron does for CODEX_HOME.
type vibeCLI struct{}

func (vibeCLI) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	path, err := exec.LookPath("vibe")
	if err != nil {
		return nil, errVibeMissing
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = vibeEnviron(env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr // its warnings on stderr never corrupt the output
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), fmt.Errorf("vibe %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()+" "+stdout.String()))
	}
	return stdout.Bytes(), nil
}

// vibeEnviron is this process's environment without VIBE_HOME, then env.
func vibeEnviron(env []string) []string {
	out := make([]string, 0, len(os.Environ())+len(env))
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k == "VIBE_HOME" || (runtime.GOOS == "windows" && strings.EqualFold(k, "VIBE_HOME")) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, env...)
}
