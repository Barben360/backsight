package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/migrate"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
)

type recordingRollbackBinaries struct{ calls []string }

func (r *recordingRollbackBinaries) Run(_ context.Context, exe string, args ...string) ([]byte, []byte, int, error) {
	r.calls = append(r.calls, exe+" "+strings.Join(args, " "))
	return nil, []byte("unexpected child call"), output.Blocked, nil
}

func rollbackMistralConfig(model string) []byte {
	return []byte(fmt.Sprintf("[server]\nurl = \"http://127.0.0.1:8888\"\n\n[llm]\nprovider = \"openai\"\nmodel = %q\nbase_url = \"https://api.mistral.ai/v1\"\n", model))
}

type mistralRollbackFixture struct {
	r                             *updateRollback
	d                             paths.Dirs
	runner                        *recordingRollbackBinaries
	currentConfig, snapshotConfig []byte
	currentState, snapshotState   []byte
	previous, target              string
}

func newMistralRollbackFixture(t *testing.T, currentModel, snapshotModel, previousVersion, targetVersion string, touched bool) *mistralRollbackFixture {
	t.Helper()
	home, _, _ := installedAt(t, previousVersion)
	d := pathsOf(home)
	previous := shimOf(t, d)
	target := binaryPath(d.Data, targetVersion, sha(fakeBody(targetVersion)))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, fakeBody(targetVersion), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(d.Data, "bin", plugin.ShimName(runtime.GOOS))
	if err := pointShim(target, shim); err != nil {
		t.Fatal(err)
	}
	f := &mistralRollbackFixture{d: d, previous: previous, target: target,
		currentConfig: rollbackMistralConfig(currentModel), snapshotConfig: rollbackMistralConfig(snapshotModel),
		currentState:  []byte("{\"schema_version\":1,\"plugin_version\":\"current\"}\n"),
		snapshotState: []byte("{\"schema_version\":1,\"plugin_version\":\"snapshot\"}\n")}
	if err := os.WriteFile(d.ConfigFile(), f.currentConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.StateFile(), f.currentState, 0o600); err != nil {
		t.Fatal(err)
	}
	if touched {
		if err := state.WriteRestoreMarker(d, state.RestoreMarker{Command: "server upgrade", Safety: "archive"}); err != nil {
			t.Fatal(err)
		}
	}
	f.runner = &recordingRollbackBinaries{}
	old := binaryExec
	binaryExec = f.runner
	t.Cleanup(func() { binaryExec = old })
	f.r = &updateRollback{d: d, shim: shim, previous: previous, target: target, removeTarget: true,
		wayBack: previous + " client install", serverTouched: touched, pluginTouched: touched, codexTouched: touched, vibeTouched: touched,
		saved: map[string][]byte{d.ConfigFile(): f.snapshotConfig, d.StateFile(): f.snapshotState},
		res:   &updateApplyResult{Installed: previousVersion, Target: targetVersion}, add: func(string, string, string) {}}
	return f
}

func (f *mistralRollbackFixture) requireRefusedBeforeWrites(t *testing.T) {
	t.Helper()
	err := f.r.run(context.Background(), errors.New("boom"))
	var oe *output.Error
	if !errors.As(err, &oe) || oe.Code != output.NeedsUser || !strings.Contains(oe.Message, "keep the newer binary or first select another model") {
		t.Fatalf("error %v, want exit 10 with the Mistral 5 way forward", err)
	}
	if raw, _ := os.ReadFile(f.d.ConfigFile()); string(raw) != string(f.currentConfig) {
		t.Errorf("config restored before the refusal:\n%s", raw)
	}
	if raw, _ := os.ReadFile(f.d.StateFile()); string(raw) != string(f.currentState) {
		t.Errorf("state restored before the refusal:\n%s", raw)
	}
	if got := shimOf(t, f.d); got != f.target {
		t.Errorf("shim moved back to %s", got)
	}
	if len(f.runner.calls) != 0 {
		t.Errorf("rollback called a binary: %q", f.runner.calls)
	}
	if _, err := os.Stat(f.target); err != nil {
		t.Errorf("the newer binary was removed: %v", err)
	}
	if f.r.res.RolledBack {
		t.Error("the refused rollback reports success")
	}
}

func TestUpdateApplyRollbackMistral5RefusesBeforeWrites(t *testing.T) {
	for _, tc := range []struct {
		name, current, snapshot, previous string
	}{
		{name: "current config", current: "mistral-5-flash", snapshot: "mistral-small-2603", previous: "1.16.0"},
		{name: "snapshotted config", current: "mistral-small-2603", snapshot: "mistral-5-nano", previous: "1.16.0"},
		{name: "dev previous", current: "mistral-5-flash", snapshot: "mistral-5-flash", previous: "dev"},
		{name: "bare hash previous", current: "mistral-5-flash", snapshot: "mistral-5-flash", previous: "abc1234"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMistralRollbackFixture(t, tc.current, tc.snapshot, tc.previous, "1.17.0", true)
			f.requireRefusedBeforeWrites(t)
		})
	}
}

func TestUpdateApplyRollbackPendingMistral5ScopesRefuse(t *testing.T) {
	for _, tc := range []struct {
		name           string
		previous, next string
	}{
		{name: "previous scope", previous: "mistral-5-flash", next: "mistral-small-2603"},
		{name: "next scope", previous: "mistral-small-2603", next: "mistral-5-nano"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMistralRollbackFixture(t, "mistral-small-2603", "mistral-small-2603", "1.16.0", "1.17.0", true)
			if err := config.UpdateSecrets(f.d.SecretsFile(), func(s *config.Secrets) error {
				s.PendingConsentRotation = &consentpkg.PendingRotation{ID: "rotation", Phase: consentpkg.PhaseStarted,
					PreviousLLM: consentpkg.LLMScope{Model: tc.previous}, NextLLM: consentpkg.LLMScope{Model: tc.next}, PreviousAPIKey: "fake-previous"}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(f.d.SecretsFile())
			f.requireRefusedBeforeWrites(t)
			after, _ := os.ReadFile(f.d.SecretsFile())
			if string(after) != string(before) {
				t.Error("rollback changed the pending recovery journal")
			}
		})
	}
}

func TestUpdateApplyRollbackMistral5AllowsSupportedAndOrdinaryVersions(t *testing.T) {
	for _, tc := range []struct {
		name, model, previous, target string
	}{
		{name: "Mistral 5 on v1.17.0", model: "mistral-5-flash", previous: "1.17.0", target: "1.18.0"},
		{name: "ordinary model on v1.16.0", model: "mistral-small-2603", previous: "1.16.0", target: "1.17.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMistralRollbackFixture(t, tc.model, tc.model, tc.previous, tc.target, false)
			err := f.r.run(context.Background(), errors.New("boom"))
			var oe *output.Error
			if !errors.As(err, &oe) || oe.Code != output.RolledBack {
				t.Fatalf("error %v, want the ordinary rollback", err)
			}
			if raw, _ := os.ReadFile(f.d.ConfigFile()); string(raw) != string(f.snapshotConfig) {
				t.Errorf("snapshot not restored:\n%s", raw)
			}
			if raw, _ := os.ReadFile(f.d.StateFile()); string(raw) != string(f.snapshotState) {
				t.Errorf("state snapshot not restored:\n%s", raw)
			}
			if got := shimOf(t, f.d); got != f.previous {
				t.Errorf("shim %s, want %s", got, f.previous)
			}
			if _, err := os.Stat(f.target); !os.IsNotExist(err) {
				t.Errorf("target still exists: %v", err)
			}
		})
	}
}

func TestUpdateApplyResumeMistral5RollbackRefused(t *testing.T) {
	home, _, bins := installedAt(t, "1.16.0")
	d := pathsOf(home)
	previous := shimOf(t, d)
	const targetVersion = "1.17.0"
	target := binaryPath(d.Data, targetVersion, sha(fakeBody(targetVersion)))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, fakeBody(targetVersion), 0o755); err != nil {
		t.Fatal(err)
	}
	currentConfig := rollbackMistralConfig("mistral-5-flash")
	if err := os.WriteFile(d.ConfigFile(), currentConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	useMistral5Preview(t, home, "mistral-5-flash", true) // active scope; the rollback guard is what this test exercises
	currentConfig, _ = os.ReadFile(d.ConfigFile())
	saved, err := takeSnapshot(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.WriteUpdateSnapshot(d, saved); err != nil {
		t.Fatal(err)
	}
	marker := state.UpdateMarker{From: "1.16.0", To: targetVersion, Previous: previous, Binary: target,
		WayBack: previous + " client install", RemoveBinary: true, StartedAt: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
	if err := state.WriteUpdateMarker(d, marker); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(d.Data, "bin", plugin.ShimName(runtime.GOOS))
	if err := pointShim(target, shim); err != nil {
		t.Fatal(err)
	}
	setBuild(t, targetVersion, "abc1234")
	bins.migrations[targetVersion] = []migrate.Migration{{ID: "0001-fails", Run: func(context.Context, migrate.Env) error {
		return errors.New("cannot migrate")
	}}}
	beforeState, err := os.ReadFile(d.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, "update", "apply", "--source", t.TempDir(), "--json")
	env := decodeApply(t, out)
	if code != output.NeedsUser || env.Error == nil || !strings.Contains(env.Error.Message, "keep the newer binary or first select another model") {
		t.Fatalf("exit %d, want 10 with the Mistral 5 way forward\n%s%s", code, out, errOut)
	}
	if raw, _ := os.ReadFile(d.ConfigFile()); string(raw) != string(currentConfig) {
		t.Errorf("resume restored the config:\n%s", raw)
	}
	if raw, _ := os.ReadFile(d.StateFile()); string(raw) != string(beforeState) {
		t.Errorf("resume restored state:\n%s", raw)
	}
	if got := shimOf(t, d); got != target {
		t.Errorf("resume moved the shim to %s", got)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("resume removed the newer binary: %v", err)
	}
	if m, err := state.ReadUpdateMarker(d); err != nil || m == nil {
		t.Errorf("resume cleared the marker: %+v %v", m, err)
	}
	for _, call := range bins.calls {
		if strings.HasPrefix(call, "1.16.0 ") {
			t.Errorf("resume called the previous binary: %q", bins.calls)
		}
	}
}
