package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/token"
)

func consentGateFixture(t *testing.T) (string, config.Config, config.Secrets, consentpkg.Record) {
	t.Helper()
	home := devInstall(t, true)
	useMistral5Preview(t, home, "mistral-5-flash", false)
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	sec, err := config.LoadSecrets(d.SecretsFile())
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
	rec := setup.NewPreviewScope(cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.BaseURL, hostID, "server", "epoch")
	rec.Acknowledged = true
	llm := consentpkg.LLMScope{Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, BaseURL: cfg.LLM.BaseURL, ReasoningEffort: cfg.LLM.ReasoningEffort, PriceInput: cfg.LLM.PriceInput, PriceCached: cfg.LLM.PriceCached, PriceOutput: cfg.LLM.PriceOutput, Currency: cfg.LLM.Currency}
	st.ConsentHostID = hostID
	st.Consent = &rec
	st.ServerLLM = &llm
	setupRec, err := setup.Load(d.SetupFile())
	if err != nil {
		t.Fatal(err)
	}
	if setupRec == nil {
		setupRec = &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	}
	setupRec.ConfirmPreviewConsent(hostID, rec)
	if err := setupRec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	return home, cfg, sec, rec
}

func TestRequireConsentStateExactScopeAndPending(t *testing.T) {
	home, cfg, sec, rec := consentGateFixture(t)
	d := pathsOf(home)
	if err := requireConsentState(d, cfg, sec); err != nil {
		t.Fatalf("exact active scope refused: %v", err)
	}
	for _, phase := range []consentpkg.Phase{consentpkg.PhaseWriteAhead, consentpkg.PhaseConfig, consentpkg.PhaseRendered, consentpkg.PhaseStarted, consentpkg.PhaseState, consentpkg.PhaseHealthy, consentpkg.PhaseVerified, consentpkg.Phase("future")} {
		pending := sec
		pending.PendingConsentRotation = &consentpkg.PendingRotation{ID: "rotation", Phase: phase, PreviousAPIKey: "fake-previous"}
		err := requireConsentState(d, cfg, pending)
		if output.CodeOf(err) != output.Blocked || !strings.Contains(err.Error(), "backsight server start") {
			t.Errorf("phase %s: exit %d, %v", phase, output.CodeOf(err), err)
		}
	}
	tests := []struct {
		name   string
		mutate func(*config.Config, *consentpkg.Record)
	}{
		{"provider", func(c *config.Config, r *consentpkg.Record) { c.LLM.Provider = "anthropic" }},
		{"model", func(c *config.Config, r *consentpkg.Record) { c.LLM.Model = "mistral-5-nano" }},
		{"endpoint", func(c *config.Config, r *consentpkg.Record) { c.LLM.BaseURL = "https://llm.example/v1" }},
		{"terms", func(c *config.Config, r *consentpkg.Record) { r.TermsVersion = "2026-01-01" }},
		{"epoch", func(c *config.Config, r *consentpkg.Record) { r.ConsentEpoch = "another" }},
		{"acknowledgment", func(c *config.Config, r *consentpkg.Record) { r.Acknowledged = false }},
		{"host", func(c *config.Config, r *consentpkg.Record) { r.HostID = "another" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			changedCfg, changedRec := cfg, rec
			tc.mutate(&changedCfg, &changedRec)
			st, err := state.Load(d.StateFile())
			if err != nil {
				t.Fatal(err)
			}
			st.Consent = &changedRec
			if err := state.Save(d.StateFile(), st); err != nil {
				t.Fatal(err)
			}
			if err := requireConsentState(d, changedCfg, sec); output.CodeOf(err) != output.NeedsUser || !strings.Contains(err.Error(), "backsight setup") {
				t.Errorf("exit %d, %v", output.CodeOf(err), err)
			}
		})
	}
}

func TestNewFlusherRefusesPendingBeforeStateWrite(t *testing.T) {
	home, cfg, sec, _ := consentGateFixture(t)
	d := pathsOf(home)
	sec.PendingConsentRotation = &consentpkg.PendingRotation{ID: "rotation", Phase: consentpkg.PhaseHealthy, PreviousAPIKey: "fake-previous"}
	before, err := os.ReadFile(d.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := newFlusher(d, home, cfg, sec, 0, true); output.CodeOf(err) != output.Blocked || !strings.Contains(err.Error(), "backsight server start") {
		t.Fatalf("exit %d, %v", output.CodeOf(err), err)
	}
	after, _ := os.ReadFile(d.StateFile())
	if string(after) != string(before) {
		t.Error("flusher construction wrote state while recovery was pending")
	}
}

func TestRenderAndExposeRefusePendingBeforeChanges(t *testing.T) {
	home, _, _, _ := consentGateFixture(t)
	d := pathsOf(home)
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		s.PendingConsentRotation = &consentpkg.PendingRotation{ID: "rotation", Phase: consentpkg.PhaseStarted, PreviousAPIKey: "fake-previous"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(d.ConfigFile())
	for _, args := range [][]string{{"server", "render"}, {"server", "expose", "--loopback"}} {
		code, _, errOut := run(t, args...)
		if code != output.Blocked || !strings.Contains(errOut, consentRecoveryCommand) {
			t.Errorf("%v: exit %d, %s", args, code, errOut)
		}
	}
	after, _ := os.ReadFile(d.ConfigFile())
	if string(after) != string(before) {
		t.Error("a refused render or expose changed config.toml")
	}
}

func TestConnectionTokenConsentGatesAndV2(t *testing.T) {
	_, cfg, sec, rec := consentGateFixture(t)
	tok, err := connectionToken(cfg, "http://192.168.1.10:8080", sec, "server", hindsight.Version{APIVersion: "1.3.1"}, &rec)
	if err != nil {
		t.Fatal(err)
	}
	encoded := token.Encode(tok)
	if !strings.HasPrefix(encoded, token.PrefixV2) || tok.Consent == nil || tok.Consent.ConsentEpoch != rec.ConsentEpoch || tok.Consent.TermsVersion != rec.TermsVersion || tok.Consent.Kind != rec.Kind || tok.Consent.NoticeURL != rec.NoticeURL {
		t.Fatalf("invalid consent token metadata: %+v", tok.Consent)
	}
	metadata, _ := json.Marshal(tok.Consent)
	if strings.Contains(string(metadata), cfg.LLM.BaseURL) || strings.Contains(string(metadata), "acknowledged") || strings.Contains(string(metadata), sec.APIKey) {
		t.Errorf("consent metadata carries a base URL, acknowledgment or key: %s", metadata)
	}
	if _, err := connectionToken(cfg, "http://192.168.1.10:8080", sec, "server", hindsight.Version{}, nil); err == nil {
		t.Error("Preview token construction fell back to bst1 without active consent")
	}
	ordinary := cfg
	ordinary.LLM.Model = "mistral-small-2603"
	ordinaryTok, err := connectionToken(ordinary, "http://192.168.1.10:8080", sec, "server", hindsight.Version{}, nil)
	if err != nil || !strings.HasPrefix(token.Encode(ordinaryTok), token.Prefix) || ordinaryTok.Consent != nil {
		t.Errorf("ordinary token changed: %+v, %v", ordinaryTok.Consent, err)
	}
	if _, err := connectionToken(ordinary, "http://192.168.1.10:8080", sec, "server", hindsight.Version{}, &rec); err == nil {
		t.Error("switching away issued a token while Preview consent was still active")
	}
}

func TestRequireConsentStateMissingAndOrdinary(t *testing.T) {
	home, cfg, sec, _ := consentGateFixture(t)
	d := pathsOf(home)
	st, _ := state.Load(d.StateFile())
	st.Consent = nil
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	if err := requireConsentState(d, cfg, sec); output.CodeOf(err) != output.NeedsUser {
		t.Errorf("missing Preview consent: exit %d, %v", output.CodeOf(err), err)
	}
	cfg.LLM.Model = "mistral-small-2603"
	if err := requireConsentState(d, cfg, sec); err != nil {
		t.Errorf("ordinary model without active consent: %v", err)
	}
	st.Consent = &consentpkg.Record{HostID: st.ConsentHostID, Provider: "openai", Model: "mistral-5-flash", Acknowledged: true}
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	if err := requireConsentState(d, cfg, sec); output.CodeOf(err) != output.NeedsUser {
		t.Errorf("switching away with active Preview consent: exit %d, %v", output.CodeOf(err), err)
	}
}
