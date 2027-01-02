package retain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/paths"
)

func TestActiveConsentMismatchHoldsFlushAndReconcile(t *testing.T) {
	root := t.TempDir()
	d := paths.Dirs{Config: filepath.Join(root, "config"), State: filepath.Join(root, "state")}
	f := Flusher{Dirs: d, LLM: config.LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1"}}
	res := f.FlushFile(context.Background(), filepath.Join(root, "missing.jsonl"), Options{})
	if res.Status != Retry || !res.Stop || !strings.Contains(res.Detail, "no active acknowledged host record") {
		t.Errorf("flush did not hold for active consent: %+v", res)
	}
	if _, err := f.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "no active acknowledged host record") {
		t.Errorf("reconcile did not hold for active consent: %v", err)
	}
}

func TestPendingRotationHoldsFlushAndReconcile(t *testing.T) {
	root := t.TempDir()
	d := paths.Dirs{Config: filepath.Join(root, "config"), State: filepath.Join(root, "state")}
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		s.APIKey = "fake-current"
		s.PendingConsentRotation = &consent.PendingRotation{ID: "rotation", Phase: consent.PhaseStarted, PreviousAPIKey: "fake-previous"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f := Flusher{Dirs: d}
	res := f.FlushFile(context.Background(), filepath.Join(root, "missing.jsonl"), Options{})
	if res.Status != Retry || !res.Stop || !strings.Contains(res.Detail, "backsight server start") {
		t.Errorf("flush was not held for recovery: %+v", res)
	}
	if _, err := f.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "backsight server start") {
		t.Errorf("reconcile was not held for recovery: %v", err)
	}
	if err := PendingRotationHold(d); err == nil || strings.Contains(err.Error(), "fake-current") || strings.Contains(err.Error(), "fake-previous") {
		t.Errorf("pending hold missing or leaked a key: %v", err)
	}
}
