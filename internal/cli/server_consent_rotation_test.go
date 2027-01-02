package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/token"
)

func previewRotationHost(t *testing.T) (string, *keyDocker, config.Config, config.Secrets, consentpkg.Record) {
	t.Helper()
	home, _, dk := tokenHost(t)
	useMistral5Preview(t, home, "mistral-5-flash", true)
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
	if err != nil || st.Consent == nil {
		t.Fatalf("active consent fixture: %+v, %v", st.Consent, err)
	}
	return home, dk, cfg, sec, *st.Consent
}

func catchConsentCrash(fn func()) (caught any) {
	defer func() { caught = recover() }()
	fn()
	return nil
}

func TestConsentRotationCrashAtEveryStepRecoversPreviousEpoch(t *testing.T) {
	phases := []consentpkg.Phase{consentpkg.PhaseWriteAhead, consentpkg.PhaseConfig, consentpkg.PhaseRendered, consentpkg.PhaseStarted, consentpkg.PhaseState, consentpkg.PhaseHealthy, consentpkg.PhaseVerified}
	for _, phase := range phases {
		t.Run(string(phase), func(t *testing.T) {
			home, dk, previousCfg, oldSec, previousConsent := previewRotationHost(t)
			d := pathsOf(home)
			nextCfg := previousCfg
			nextCfg.LLM.Model = "mistral-5-nano"
			nextConsent := previousConsent
			nextConsent.Model = nextCfg.LLM.Model
			nextConsent.ConsentEpoch = "new-epoch"
			nextConsent.Acknowledged = true
			oldConsentAfterStep := consentAfterStep
			consentAfterStep = func(got consentpkg.Phase) error {
				if got == phase {
					panic(got)
				}
				return nil
			}
			defer func() { consentAfterStep = oldConsentAfterStep }()
			var runErr error
			caught := catchConsentCrash(func() {
				_, id, err := beginConsentRotation(d, previousCfg, nextCfg, &nextConsent)
				if err != nil {
					runErr = err
					return
				}
				_, _, runErr = continueConsentRotation(context.Background(), d, home, nextCfg, id)
			})
			consentAfterStep = nil
			if caught == nil || runErr != nil {
				t.Fatalf("crash at %s: caught %v, err %v", phase, caught, runErr)
			}
			pendingSec, err := config.LoadSecrets(d.SecretsFile())
			if err != nil || pendingSec.PendingConsentRotation == nil {
				t.Fatalf("crash left no recovery journal: %+v, %v", pendingSec.PendingConsentRotation, err)
			}
			if err := requireConsentState(d, nextCfg, pendingSec); output.CodeOf(err) != output.Blocked {
				t.Fatalf("pending rotation did not refuse normal operation: %v", err)
			}
			recoveredSec, _, err := recoverPendingRotation(context.Background(), d, home, nextCfg)
			if err != nil {
				t.Fatalf("recovery: %v", err)
			}
			if recoveredSec.APIKey != oldSec.APIKey || recoveredSec.PendingConsentRotation != nil || recoveredSec.LLMAPIKey != oldSec.LLMAPIKey {
				t.Error("recovery did not restore exactly the previous server and provider keys")
			}
			recoveredCfg, err := config.Load(d.ConfigFile(), d, home)
			if err != nil || recoveredCfg.LLM != previousCfg.LLM {
				t.Errorf("recovery LLM config drifted: %+v, %v", recoveredCfg.LLM, err)
			}
			st, err := state.Load(d.StateFile())
			if err != nil || st.Consent == nil || !st.Consent.SameScope(previousConsent) || st.Consent.ConsentEpoch != previousConsent.ConsentEpoch {
				t.Errorf("recovery restored the wrong consent epoch: %+v, %v", st.Consent, err)
			}
			if err := requireConsentState(d, recoveredCfg, recoveredSec); err != nil {
				t.Errorf("recovered previous key and epoch do not match: %v", err)
			}
			if len(dk.keys) == 0 || dk.keys[len(dk.keys)-1] != oldSec.APIKey {
				t.Errorf("server was not redeployed on the previous key: %d starts", len(dk.keys))
			}
			if env := mustRead(t, filepath.Join(composeDir(home), ".env")); strings.Contains(env, "mistral-5-nano") || !strings.Contains(env, "mistral-5-flash") {
				t.Error("the server was not redeployed on the previous model")
			}
		})
	}
}

func crashRotationAt(t *testing.T, home string, previousCfg, nextCfg config.Config, nextConsent *consentpkg.Record, phase consentpkg.Phase) {
	t.Helper()
	d := pathsOf(home)
	oldHook := consentAfterStep
	consentAfterStep = func(got consentpkg.Phase) error {
		if got == phase {
			panic(got)
		}
		return nil
	}
	defer func() { consentAfterStep = oldHook }()
	var runErr error
	caught := catchConsentCrash(func() {
		_, id, err := beginConsentRotation(d, previousCfg, nextCfg, nextConsent)
		if err != nil {
			runErr = err
			return
		}
		_, _, runErr = continueConsentRotation(context.Background(), d, home, nextCfg, id)
	})
	consentAfterStep = nil
	if caught == nil || runErr != nil {
		t.Fatalf("crash at %s: caught %v, err %v", phase, caught, runErr)
	}
}

func TestTokenRecoversCrashWithoutIssuingAndStartRecovers(t *testing.T) {
	t.Run("token", func(t *testing.T) {
		home, _, previousCfg, oldSec, previousConsent := previewRotationHost(t)
		nextCfg := previousCfg
		nextCfg.LLM.Model = "mistral-5-nano"
		nextConsent := previousConsent
		nextConsent.Model = nextCfg.LLM.Model
		nextConsent.ConsentEpoch = "new-epoch"
		crashRotationAt(t, home, previousCfg, nextCfg, &nextConsent, consentpkg.PhaseState)
		out := filepath.Join(t.TempDir(), "join.token")
		code, _, errOut := run(t, "server", "token", "--out", out)
		if code != output.RolledBack || !strings.Contains(errOut, "no token was issued") {
			t.Fatalf("exit %d, %s", code, errOut)
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("token was written during recovery: %v", err)
		}
		d := pathsOf(home)
		sec, _ := config.LoadSecrets(d.SecretsFile())
		cfg, _ := config.Load(d.ConfigFile(), d, home)
		st, _ := state.Load(d.StateFile())
		if sec.PendingConsentRotation != nil || sec.APIKey != oldSec.APIKey || cfg.LLM != previousCfg.LLM || st.Consent == nil || st.Consent.ConsentEpoch != previousConsent.ConsentEpoch {
			t.Errorf("token recovery did not restore the previous scope: pending %v, config %+v, consent %+v", sec.PendingConsentRotation, cfg.LLM, st.Consent)
		}
	})
	t.Run("start", func(t *testing.T) {
		home, _, previousCfg, oldSec, previousConsent := previewRotationHost(t)
		nextCfg := previousCfg
		nextCfg.LLM.Model = "mistral-5-nano"
		nextConsent := previousConsent
		nextConsent.Model = nextCfg.LLM.Model
		nextConsent.ConsentEpoch = "new-epoch"
		crashRotationAt(t, home, previousCfg, nextCfg, &nextConsent, consentpkg.PhaseHealthy)
		code, out, errOut := run(t, "server", "start")
		if code != output.OK || !strings.Contains(out, "recovered the previous key") {
			t.Fatalf("exit %d\n%s%s", code, out, errOut)
		}
		d := pathsOf(home)
		sec, _ := config.LoadSecrets(d.SecretsFile())
		cfg, _ := config.Load(d.ConfigFile(), d, home)
		st, _ := state.Load(d.StateFile())
		if sec.PendingConsentRotation != nil || sec.APIKey != oldSec.APIKey || cfg.LLM != previousCfg.LLM || st.Consent == nil || st.Consent.ConsentEpoch != previousConsent.ConsentEpoch {
			t.Errorf("start recovery did not restore the previous scope")
		}
	})
}

func TestServerTokenIssuesBst2OnlyFromActiveConsent(t *testing.T) {
	_, _, cfg, sec, active := previewRotationHost(t)
	out := filepath.Join(t.TempDir(), "join.token")
	code, stdout, errOut := run(t, "server", "token", "--out", out)
	if code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, stdout, errOut)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	encoded := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(encoded, token.PrefixV2) {
		t.Fatalf("Preview host issued a non-bst2 token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, token.PrefixV2))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		APIKey  string            `json:"api_key"`
		Consent map[string]string `json:"consent"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.APIKey != sec.APIKey || doc.Consent["consent_epoch"] != active.ConsentEpoch || doc.Consent["terms_version"] != active.TermsVersion || doc.Consent["kind"] != active.Kind || doc.Consent["notice_url"] != active.NoticeURL {
		t.Errorf("token does not carry the active key and exact consent metadata")
	}
	if len(doc.Consent) != 4 || strings.Contains(string(payload), cfg.LLM.BaseURL) {
		t.Errorf("token metadata has extra fields or the base URL: %s", payload)
	}
}

func TestInstallActivatesPreviewAndSwitchingAwayRotatesOrdinary(t *testing.T) {
	home := isolate(t)
	withCompose(t)
	port := fakeHindsight(t)
	t.Setenv("LLM", "fakellmkey")
	if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
		t.Fatal(errOut)
	}
	installArgs := []string{"server", "install", "--api-port", strconv.Itoa(port), "--ui-port", "19999", "--provider", "mistral", "--model", "mistral-5-flash", "--answer", "ack_preview=yes"}
	code, out, errOut := run(t, installArgs...)
	if code != output.NeedsUser || !strings.Contains(out+errOut, "llm_api_key") {
		t.Fatalf("first Preview install did not reach key reconfirmation: exit %d\n%s%s", code, out, errOut)
	}
	// The first key was recorded for the default provider scope. Confirm it
	// again for Mistral, then resume the same acknowledged install.
	if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
		t.Fatal(errOut)
	}
	code, out, errOut = run(t, installArgs...)
	if code != output.OK {
		t.Fatalf("first Preview install: exit %d\n%s%s", code, out, errOut)
	}
	d := pathsOf(home)
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	sec, _ := config.LoadSecrets(d.SecretsFile())
	st, _ := state.Load(d.StateFile())
	if st.Consent == nil || !st.Consent.Acknowledged || st.Consent.Provider != "openai" || st.Consent.EndpointHost != "api.mistral.ai" || st.ServerLLM == nil || sec.PendingConsentRotation != nil {
		t.Fatalf("first install did not activate the exact scope: %+v", st.Consent)
	}
	if err := requireConsentState(d, cfg, sec); err != nil {
		t.Fatalf("active first-install scope does not pass: %v", err)
	}
	before := sec
	if code, _, errOut := run(t, "server", "install"); code != output.OK {
		t.Fatalf("idempotent Preview install: %s", errOut)
	}
	if after, _ := config.LoadSecrets(d.SecretsFile()); after != before {
		t.Error("an unchanged Preview reinstall rotated credentials")
	}

	oldKey, oldEpoch := sec.APIKey, st.Consent.ConsentEpoch
	cfg.LLM.Model = "mistral-small-2603"
	if err := writeLLMConfig(d.ConfigFile(), d, home, cfg.LLM); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run(t, "server", "install")
	if code != output.OK {
		t.Fatalf("switch away: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ = state.Load(d.StateFile())
	cfg, _ = config.Load(d.ConfigFile(), d, home)
	if sec.APIKey == oldKey || sec.PendingConsentRotation != nil || sec.LLMAPIKey != "fakellmkey" || st.Consent != nil || st.ServerLLM == nil || st.ServerLLM.Model != "mistral-small-2603" {
		t.Errorf("switch away did not rotate to a clean ordinary credential: key changed %v, pending %v, consent %+v, LLM %+v", sec.APIKey != oldKey, sec.PendingConsentRotation, st.Consent, st.ServerLLM)
	}
	if oldEpoch == "" || st.Consent != nil {
		t.Error("the old Preview epoch remained active")
	}
	if err := requireConsentState(d, cfg, sec); err != nil {
		t.Errorf("ordinary scope after switching away: %v", err)
	}
}

func TestSetupRotatesConsentAcrossModelChanges(t *testing.T) {
	home, _ := setupMachine(t)
	withLLMKey(t, home)
	d := pathsOf(home)
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		config.GenerateMissing(s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sec, _ := config.LoadSecrets(d.SecretsFile())
	requireKey.Store(true)
	acceptedKey.Store(sec.APIKey)
	dk := &keyDocker{}
	oldRunner, oldPoll, oldTimeout := composeRunner, healthPoll, healthTimeout
	composeRunner, healthPoll, healthTimeout = dk, 5*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { composeRunner, healthPoll, healthTimeout = oldRunner, oldPoll, oldTimeout })
	code, out, errOut := run(t, "setup", "--answer", "provider=mistral", "--answer", "model=mistral-small-2603", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("initial Small 4 setup: exit %d\n%s%s", code, out, errOut)
	}
	port := fakeHindsight(t)
	raw, err := os.ReadFile(d.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	editedURL := strings.Replace(string(raw), `url = "http://127.0.0.1:8888"`, `url = "http://127.0.0.1:`+strconv.Itoa(port)+`"`, 1)
	if editedURL == string(raw) {
		t.Fatalf("config has no setup URL:\n%s", raw)
	}
	if err := os.WriteFile(d.ConfigFile(), []byte(editedURL), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "server", "render"); code != output.OK { // deployed: setup's server install is a fake here
		t.Fatalf("render: exit %d\n%s%s", code, out, errOut)
	}
	cfg, _ := config.Load(d.ConfigFile(), d, home)
	st, _ := state.Load(d.StateFile())
	deployed := llmScopeOf(cfg.LLM)
	st.ServerLLM = &deployed
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	editModel := func(from, to string) {
		t.Helper()
		raw, err := os.ReadFile(d.ConfigFile())
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(string(raw), `model = "`+from+`"`, `model = "`+to+`"`, 1)
		if edited == string(raw) {
			t.Fatalf("config has no %s", from)
		}
		if err := os.WriteFile(d.ConfigFile(), []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	editModel("mistral-small-2603", "mistral-5-flash")
	oldKey := sec.APIKey
	code, out, errOut = run(t, "setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("Flash setup: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ = state.Load(d.StateFile())
	flashEpoch := ""
	if st.Consent != nil {
		flashEpoch = st.Consent.ConsentEpoch
	}
	if sec.APIKey == oldKey || sec.PendingConsentRotation != nil || st.Consent == nil || st.Consent.Model != "mistral-5-flash" || flashEpoch == "" {
		t.Fatalf("setup did not rotate into Flash: %+v", st.Consent)
	}
	cfg, _ = config.Load(d.ConfigFile(), d, home)
	if err := requireConsentState(d, cfg, sec); err != nil {
		t.Fatalf("Flash active scope: %v", err)
	}
	flashKey := sec.APIKey
	code, out, errOut = run(t, "setup", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("same-scope setup: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ = state.Load(d.StateFile())
	if sec.APIKey != flashKey || st.Consent == nil || st.Consent.ConsentEpoch != flashEpoch {
		t.Error("same-scope setup rotated the key or epoch")
	}

	editModel("mistral-5-flash", "mistral-5-nano")
	code, out, errOut = run(t, "setup", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.NeedsUser || !strings.Contains(out+errOut, "ack_preview") {
		t.Fatalf("Nano without acknowledgment: exit %d\n%s%s", code, out, errOut)
	}
	code, out, errOut = run(t, "setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("Nano setup: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ = state.Load(d.StateFile())
	if sec.APIKey == flashKey || st.Consent == nil || st.Consent.Model != "mistral-5-nano" || st.Consent.ConsentEpoch == flashEpoch {
		t.Error("Nano did not receive a fresh key and epoch")
	}
	nanoKey := sec.APIKey

	editModel("mistral-5-nano", "mistral-small-2603")
	code, out, errOut = run(t, "setup", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("switch away through setup: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ = state.Load(d.StateFile())
	if sec.APIKey == nanoKey || sec.PendingConsentRotation != nil || st.Consent != nil || st.ServerLLM == nil || st.ServerLLM.Model != "mistral-small-2603" {
		t.Error("setup did not rotate back to an ordinary credential")
	}
}

func TestConsentRotationErrorRecoversAndFailedRecoveryStaysPending(t *testing.T) {
	t.Run("error rolls back", func(t *testing.T) {
		home, _, previousCfg, oldSec, previousConsent := previewRotationHost(t)
		d := pathsOf(home)
		nextCfg := previousCfg
		nextCfg.LLM.Model = "mistral-5-nano"
		nextConsent := previousConsent
		nextConsent.Model = nextCfg.LLM.Model
		nextConsent.ConsentEpoch = "new-epoch"
		oldHook := consentAfterStep
		failures := 0
		consentAfterStep = func(phase consentpkg.Phase) error {
			if phase == consentpkg.PhaseHealthy && failures == 0 {
				failures++
				return errors.New("fake health failure")
			}
			return nil
		}
		defer func() { consentAfterStep = oldHook }()
		_, id, err := beginConsentRotation(d, previousCfg, nextCfg, &nextConsent)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = continueConsentRotation(context.Background(), d, home, nextCfg, id)
		consentAfterStep = nil
		if output.CodeOf(err) != output.RolledBack {
			t.Fatalf("exit %d, %v", output.CodeOf(err), err)
		}
		sec, _ := config.LoadSecrets(d.SecretsFile())
		st, _ := state.Load(d.StateFile())
		if sec.APIKey != oldSec.APIKey || sec.PendingConsentRotation != nil || st.Consent == nil || st.Consent.ConsentEpoch != previousConsent.ConsentEpoch {
			t.Errorf("automatic recovery left the new key or epoch: key equal %v, pending %v, consent %+v", sec.APIKey == oldSec.APIKey, sec.PendingConsentRotation, st.Consent)
		}
	})
	t.Run("failed recovery keeps journal", func(t *testing.T) {
		home, dk, previousCfg, _, previousConsent := previewRotationHost(t)
		d := pathsOf(home)
		nextCfg := previousCfg
		nextCfg.LLM.Model = "mistral-5-nano"
		nextConsent := previousConsent
		nextConsent.Model = nextCfg.LLM.Model
		nextConsent.ConsentEpoch = "new-epoch"
		dk.only = "neither-key"
		_, id, err := beginConsentRotation(d, previousCfg, nextCfg, &nextConsent)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = continueConsentRotation(context.Background(), d, home, nextCfg, id)
		if output.CodeOf(err) != output.Partial || !strings.Contains(err.Error(), consentRecoveryCommand) {
			t.Fatalf("exit %d, %v", output.CodeOf(err), err)
		}
		sec, loadErr := config.LoadSecrets(d.SecretsFile())
		if loadErr != nil || sec.PendingConsentRotation == nil {
			t.Fatalf("failed recovery cleared the journal: %+v, %v", sec.PendingConsentRotation, loadErr)
		}
		if _, statErr := os.Stat(d.ConfigFile()); statErr != nil {
			t.Fatal(statErr)
		}
	})
}
