package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fileimport"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// useMistral5Preview points an isolated dev install at the native Mistral
// endpoint, with explicit test prices so backfill's budget remains usable.
// When acknowledge is true it records the current exact scope through the
// same helper as the interactive acknowledgment; when false it leaves any
// earlier record untouched, which is how a hand-edited model becomes stale.
func useMistral5Preview(t *testing.T, home, model string, acknowledge bool) consentpkg.Record {
	t.Helper()
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.LLM.Provider = "openai"
	cfg.LLM.Model = model
	cfg.LLM.BaseURL = "https://api.mistral.ai/v1"
	if err := writeLLMConfig(d.ConfigFile(), d, home, cfg.LLM); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	if !acknowledge {
		return consentpkg.Record{}
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil {
		t.Fatal(err)
	}
	st, err := state.Load(d.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	hostID, err := st.EnsureConsentHostID()
	if err != nil {
		t.Fatal(err)
	}
	scope, err := confirmPreviewScope(d, "test preview acknowledgment", cfg, rec, hostID, "")
	if err != nil {
		t.Fatal(err)
	}
	// This fixture represents a host whose acknowledged rotation already
	// finished: active state and the deployed LLM scope match the config.
	st, err = state.Load(d.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	st.Consent = &scope
	llm := llmScopeOf(cfg.LLM)
	st.ServerLLM = &llm
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestRetainFlushPreviewSessionRequiresFlag(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withClock(t, time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC))
	writeTranscript(t, home, "old", time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	d := pathsOf(home)
	before := retained.Load()
	stateBefore := mustRead(t, d.StateFile())
	code, _, errOut := run(t, "retain", "flush", "--session", "old")
	if code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") {
		t.Errorf("exit %d, want %d and --allow-preview:\n%s", code, output.NeedsUser, errOut)
	}
	if retained.Load() != before || mustRead(t, d.StateFile()) != stateBefore {
		t.Errorf("refusal sent or wrote state: retained %d", retained.Load()-before)
	}
	code, out, errOut := run(t, "retain", "flush", "--session", "old", "--allow-preview")
	if code != output.OK || retained.Load() != before+1 {
		t.Errorf("allowed flush: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
}

func TestRetainFlushPreviewOrdinaryNeedsNoBulkFlag(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withClock(t, time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	run(t, "jobs", "tick") // live retain starts before the session
	writeTranscript(t, home, "live", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	withClock(t, time.Date(2026, 10, 24, 9, 31, 0, 0, time.UTC))
	before := retained.Load()
	code, out, errOut := run(t, "retain", "flush")
	if code != output.OK || retained.Load() != before+1 {
		t.Errorf("ordinary flush: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
	}
}

func TestRetryQuarantinePreviewRequiresFlag(t *testing.T) {
	home := devInstall(t, true)
	useMistral5Preview(t, home, "mistral-5-flash", true)
	d := pathsOf(home)
	if err := os.MkdirAll(d.CursorsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	cursor := filepath.Join(d.CursorsDir(), "s1.json")
	if err := os.WriteFile(cursor, []byte(`{"quarantined":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stateBefore := mustRead(t, d.StateFile())
	code, _, errOut := run(t, "retain", "retry-quarantine")
	if code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") {
		t.Errorf("exit %d, want %d and --allow-preview:\n%s", code, output.NeedsUser, errOut)
	}
	if _, err := os.Stat(cursor); err != nil || mustRead(t, d.StateFile()) != stateBefore {
		t.Errorf("refusal released the cursor or wrote state: %v", err)
	}
	code, out, errOut := run(t, "retain", "retry-quarantine", "--allow-preview")
	if code != output.OK {
		t.Errorf("allowed retry: exit %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(cursor); !os.IsNotExist(err) {
		t.Errorf("allowed retry did not release the cursor: %v", err)
	}
}

func TestBackfillPreviewQueueStoresExactScopeAndTickEnforcesIt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		staleModel bool
	}{
		{name: "same scope sends"},
		{name: "model change holds", staleModel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			fastBackfill(t)
			oldSession(t, home, "queued", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
			scope := useMistral5Preview(t, home, "mistral-5-flash", true)
			before := retained.Load()
			code, out, errOut := run(t, "retain", "backfill", "--allow-preview", "--queue")
			if code != output.OK || retained.Load() != before {
				t.Fatalf("queue: exit %d, retained %d\n%s\n%s", code, retained.Load()-before, out, errOut)
			}
			d := pathsOf(home)
			st, err := state.Load(d.StateFile())
			if err != nil {
				t.Fatal(err)
			}
			if st.Backfill == nil || len(st.Backfill.Sessions) != 1 || st.Backfill.PreviewConsent == nil ||
				!st.Backfill.PreviewConsent.Acknowledged || !st.Backfill.PreviewConsent.SameScope(scope) {
				t.Fatalf("queued scope: %+v, want %+v", st.Backfill, scope)
			}
			if tc.staleModel {
				useMistral5Preview(t, home, "mistral-5-nano", false)
			}
			code, out, errOut = run(t, "jobs", "tick")
			st, err = state.Load(d.StateFile())
			if err != nil {
				t.Fatal(err)
			}
			if tc.staleModel {
				if !strings.Contains(out+errOut, "backfill held") || retained.Load() != before || st.Backfill == nil || len(st.Backfill.Sessions) != 1 {
					t.Errorf("stale scope: exit %d, retained %d, queue %+v\n%s\n%s", code, retained.Load()-before, st.Backfill, out, errOut)
				}
				return
			}
			if code != output.OK || retained.Load() != before+1 || st.Backfill == nil || len(st.Backfill.Sessions) != 0 {
				t.Errorf("same scope: exit %d, retained %d, queue %+v\n%s\n%s", code, retained.Load()-before, st.Backfill, out, errOut)
			}
		})
	}
}

func TestImportPreviewRequiresFlagAndExactScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		acknowledge bool
		staleModel  bool
		args        []string
		wantInErr   string
		wantCode    int
	}{
		{name: "missing flag", acknowledge: true, wantInErr: "--allow-preview", wantCode: output.NeedsUser},
		{name: "flag without acknowledgment", args: []string{"--allow-preview"}, wantInErr: "acknowledged", wantCode: output.NeedsUser},
		{name: "flag with stale acknowledgment", acknowledge: true, staleModel: true, args: []string{"--allow-preview"}, wantInErr: "acknowledged", wantCode: output.NeedsUser},
		{name: "plan remains read only", wantCode: output.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := importHome(t)
			fastBackfill(t)
			root := importTree(t, map[string]string{"a.md": "alpha"})
			useMistral5Preview(t, home, "mistral-5-flash", tc.acknowledge)
			if tc.staleModel {
				useMistral5Preview(t, home, "mistral-5-nano", false)
			}
			args := []string{"import", root}
			if tc.wantCode == output.OK {
				args = append(args, "--plan")
			} else {
				args = append(args, tc.args...)
			}
			before, writesBefore := retained.Load(), len(bankWrites())
			code, _, errOut := run(t, args...)
			if code != tc.wantCode || (tc.wantInErr != "" && !strings.Contains(errOut, tc.wantInErr)) {
				t.Errorf("exit %d, want %d and %q in stderr:\n%s", code, tc.wantCode, tc.wantInErr, errOut)
			}
			if retained.Load() != before || len(bankWrites()) != writesBefore {
				t.Errorf("refusal sent or wrote to the bank: retained %d, writes %d", retained.Load()-before, len(bankWrites())-writesBefore)
			}
			all, err := fileimport.ListManifests(pathsOf(home).ImportDir())
			if err != nil {
				t.Fatal(err)
			}
			if len(all) != 0 {
				t.Errorf("refusal wrote import manifests: %+v", all)
			}
		})
	}
}

func TestImportPreviewQueueStoresExactScopeAndTickEnforcesIt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		staleModel bool
	}{
		{name: "same scope sends"},
		{name: "model change holds", staleModel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := importHome(t)
			fastBackfill(t)
			root := importTree(t, map[string]string{"a.md": "alpha"})
			scope := useMistral5Preview(t, home, "mistral-5-flash", true)
			code, _, errOut := run(t, "import", root, "--allow-preview")
			if code != output.OK {
				t.Fatalf("queue: exit %d %s", code, errOut)
			}
			m := manifestOf(t, home)
			if m.PreviewConsent == nil || !m.PreviewConsent.Acknowledged || !m.PreviewConsent.SameScope(scope) {
				t.Fatalf("queued scope: %+v, want %+v", m.PreviewConsent, scope)
			}
			if tc.staleModel {
				useMistral5Preview(t, home, "mistral-5-nano", false)
			}
			before := len(importDocs())
			res := tick(t)
			m = manifestOf(t, home)
			if tc.staleModel {
				if len(importDocs()) != before || len(m.Unsent()) != 1 || !strings.Contains(res.Import, "held") {
					t.Errorf("stale scope: sent %v, manifest %+v, tick import %q", importDocs()[before:], m, res.Import)
				}
				return
			}
			if len(importDocs()) != before+1 || len(m.Unsent()) != 0 {
				t.Errorf("same scope: sent %v, manifest %+v, tick import %q", importDocs()[before:], m, res.Import)
			}
		})
	}
}

func TestImportCodexPreviewRequiresFlag(t *testing.T) {
	home := importHome(t)
	fastBackfill(t)
	codex := codexStoreHome(t, "v2", time.Date(2026, 11, 10, 20, 0, 0, 0, time.UTC))
	useMistral5Preview(t, home, "mistral-5-flash", true)
	code, _, errOut := run(t, "import", "--from", "codex", "--codex-home", codex)
	if code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") {
		t.Errorf("exit %d, want %d and --allow-preview:\n%s", code, output.NeedsUser, errOut)
	}
	all, err := fileimport.ListManifests(pathsOf(home).ImportDir())
	if err != nil || len(all) != 0 {
		t.Errorf("refusal wrote import manifests: %+v, %v", all, err)
	}
}

func TestBackfillPreviewRequiresFlagAndExactScope(t *testing.T) {
	for _, tc := range []struct {
		name        string
		acknowledge bool
		staleModel  bool
		args        []string
		wantInErr   string
	}{
		{name: "missing flag", acknowledge: true, wantInErr: "--allow-preview"},
		{name: "flag without acknowledgment", args: []string{"--allow-preview"}, wantInErr: "acknowledged"},
		{name: "flag with stale acknowledgment", acknowledge: true, staleModel: true, args: []string{"--allow-preview"}, wantInErr: "acknowledged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := devInstall(t, true)
			pointAt(t, home, fakeHindsight(t))
			fastBackfill(t)
			oldSession(t, home, "preview", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
			useMistral5Preview(t, home, "mistral-5-flash", tc.acknowledge)
			if tc.staleModel {
				useMistral5Preview(t, home, "mistral-5-nano", false)
			}
			before := retained.Load()
			code, _, errOut := run(t, append([]string{"retain", "backfill"}, tc.args...)...)
			if code != output.NeedsUser || !strings.Contains(errOut, tc.wantInErr) {
				t.Errorf("exit %d, want %d and %q in stderr:\n%s", code, output.NeedsUser, tc.wantInErr, errOut)
			}
			if retained.Load() != before {
				t.Errorf("refusal sent %d items", retained.Load()-before)
			}
			st, err := state.Load(pathsOf(home).StateFile())
			if err != nil {
				t.Fatal(err)
			}
			if st.Backfill != nil {
				t.Errorf("refusal wrote a backfill queue: %+v", st.Backfill)
			}
		})
	}
}
