package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// deployedSmall4 is a Small 4 server set up and deployed through setup, its
// provider key confirmed for Mistral, answering on a fake that checks the
// server key.
func deployedSmall4(t *testing.T) (home string, dk *keyDocker) {
	t.Helper()
	home, _ = setupMachine(t)
	withLLMKey(t, home)
	d := pathsOf(home)
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { config.GenerateMissing(s); return nil }); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "setup", "--answer", "provider=mistral", "--answer", "model=mistral-small-2603", "--answer", "consent=yes", "--non-interactive", "--json"); code != output.OK {
		t.Fatalf("Small 4 setup: exit %d\n%s%s", code, out, errOut)
	}
	raw := mustRead(t, d.ConfigFile())
	edited := strings.Replace(raw, `url = "http://127.0.0.1:8888"`, `url = "http://127.0.0.1:`+strconv.Itoa(fakeHindsight(t))+`"`, 1)
	if edited == raw {
		t.Fatalf("config has no setup URL:\n%s", raw)
	}
	if err := os.WriteFile(d.ConfigFile(), []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	dk = &keyDocker{}
	oldRunner, oldPoll, oldTimeout := composeRunner, healthPoll, healthTimeout
	composeRunner, healthPoll, healthTimeout = dk, 5*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { composeRunner, healthPoll, healthTimeout = oldRunner, oldPoll, oldTimeout })
	sec, _ := config.LoadSecrets(d.SecretsFile())
	requireKey.Store(true)
	acceptedKey.Store(sec.APIKey)
	if code, out, errOut := run(t, "server", "render"); code != output.OK {
		t.Fatalf("render: exit %d\n%s%s", code, out, errOut)
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Update(d, "test", func(st *state.State) error {
		scope := llmScopeOf(cfg.LLM)
		st.ServerLLM = &scope
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return home, dk
}

// switchToFlash edits the Small 4 model of config.toml, as a user would.
func switchToFlash(t *testing.T, home string) {
	const from, to = `model = "mistral-small-2603"`, `model = "mistral-5-flash"`
	t.Helper()
	path := pathsOf(home).ConfigFile()
	raw := mustRead(t, path)
	edited := strings.Replace(raw, from, to, 1)
	if edited == raw {
		t.Fatalf("config has no %s:\n%s", from, raw)
	}
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A first install holds no credential any client could have: an install that
// stopped before its server ran resumes as an install, never as a rotation.
func TestSetupResumesAFirstPreviewInstallWithoutRotating(t *testing.T) {
	home, f := setupMachine(t)
	withLLMKey(t, home)
	d := pathsOf(home)
	f.fail["server install"] = &output.Error{Code: output.Blocked, Message: "the image could not be pulled"}
	answers := []string{"setup", "--answer", "api_port=" + strconv.Itoa(closedPort(t)), "--answer", "provider=mistral", "--answer", "model=mistral-5-flash", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json"}
	if code, out, _ := run(t, answers...); code == output.OK {
		t.Fatalf("the failed install passed:\n%s", out)
	}
	// server install generates the server's keys before it pulls.
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { config.GenerateMissing(s); return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ := config.LoadSecrets(d.SecretsFile())
	dk := &keyDocker{}
	oldRunner, oldPoll, oldTimeout := composeRunner, healthPoll, healthTimeout
	composeRunner, healthPoll, healthTimeout = dk, 5*time.Millisecond, 50*time.Millisecond // a rotation here would wait for a server
	t.Cleanup(func() { composeRunner, healthPoll, healthTimeout = oldRunner, oldPoll, oldTimeout })
	delete(f.fail, "server install")
	f.calls = nil
	code, out, errOut := run(t, "setup", "--resume", "--non-interactive", "--json")
	if code != output.OK || !slices.Contains(f.commands(), "server install") {
		t.Fatalf("resume: exit %d, steps %v\n%s%s", code, f.commands(), out, errOut)
	}
	after, _ := config.LoadSecrets(d.SecretsFile())
	if after.PendingConsentRotation != nil || after.APIKey != before.APIKey || len(dk.keys) != 0 {
		t.Errorf("a first install was rotated: pending %v, key kept %v, %d start(s)", after.PendingConsentRotation != nil, after.APIKey == before.APIKey, len(dk.keys))
	}
}

// Another provider's key must be confirmed before the server runs on the new
// provider: nothing is rotated until it is, and the rotation then goes on.
func TestSetupConfirmsTheProviderKeyBeforeRotatingIntoPreview(t *testing.T) {
	home, dk := deployedSmall4(t)
	d := pathsOf(home)
	// The key on record is another endpoint's.
	rec, err := setup.Load(d.SetupFile())
	if err != nil || rec == nil {
		t.Fatalf("setup record: %v", err)
	}
	rec.ConfirmLLMKey("openai", "")
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	switchToFlash(t, home)
	before, _ := config.LoadSecrets(d.SecretsFile())
	answers := []string{"setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json"}
	code, out, errOut := run(t, answers...)
	if code != output.NeedsUser && code != output.Partial || !strings.Contains(out+errOut, "secret set llm_api_key") {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	sec, _ := config.LoadSecrets(d.SecretsFile())
	if sec.APIKey != before.APIKey || sec.PendingConsentRotation != nil || len(dk.keys) != 0 {
		t.Fatalf("rotated on an unconfirmed provider key: key kept %v, pending %v, %d start(s)", sec.APIKey == before.APIKey, sec.PendingConsentRotation != nil, len(dk.keys))
	}
	t.Setenv("LLM", "fakellmkey")
	if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
		t.Fatal(errOut)
	}
	code, out, errOut = run(t, answers...)
	if code != output.OK {
		t.Fatalf("confirmed: exit %d\n%s%s", code, out, errOut)
	}
	sec, _ = config.LoadSecrets(d.SecretsFile())
	st, _ := state.Load(d.StateFile())
	if sec.APIKey == before.APIKey || sec.PendingConsentRotation != nil || st.Consent == nil || st.Consent.Model != "mistral-5-flash" {
		t.Errorf("the confirmed rotation did not finish: key changed %v, pending %v, consent %+v", sec.APIKey != before.APIKey, sec.PendingConsentRotation != nil, st.Consent)
	}
}

// setup killed in the middle of its rotation: the next setup puts the
// previous key and [llm] back, says so, and a rerun works from there.
func TestSetupRecoversItsOwnInterruptedRotation(t *testing.T) {
	for _, phase := range []consentpkg.Phase{consentpkg.PhaseConfig, consentpkg.PhaseStarted, consentpkg.PhaseVerified} {
		t.Run(string(phase), func(t *testing.T) {
			home, dk := deployedSmall4(t)
			d := pathsOf(home)
			before, _ := config.LoadSecrets(d.SecretsFile())
			switchToFlash(t, home)
			answers := []string{"setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json"}
			consentAfterStep = func(got consentpkg.Phase) error {
				if got == phase {
					panic(got)
				}
				return nil
			}
			t.Cleanup(func() { consentAfterStep = nil })
			if caught := catchConsentCrash(func() { run(t, answers...) }); caught == nil {
				t.Fatal("setup did not reach the rotation step")
			}
			consentAfterStep = nil
			for _, lock := range []string{d.MaintenanceLock(), filepath.Join(d.LocksDir(), "server.lock"), filepath.Join(d.LocksDir(), "setup.lock")} {
				_ = os.Remove(lock) // a killed process's locks are stale; this one lives on
			}
			if sec, _ := config.LoadSecrets(d.SecretsFile()); sec.PendingConsentRotation == nil {
				t.Fatal("the crash left no journal")
			}
			code, out, errOut := run(t, answers...)
			if code != output.RolledBack || !strings.Contains(out+errOut, "mistral-small-2603") {
				t.Fatalf("recovery: exit %d, want %d and the model put back\n%s%s", code, output.RolledBack, out, errOut)
			}
			sec, _ := config.LoadSecrets(d.SecretsFile())
			cfg, _ := config.Load(d.ConfigFile(), d, home)
			st, _ := state.Load(d.StateFile())
			if sec.APIKey != before.APIKey || sec.PendingConsentRotation != nil || cfg.LLM.Model != "mistral-small-2603" || st.Consent != nil {
				t.Fatalf("not put back: key %v, pending %v, model %s, consent %+v", sec.APIKey == before.APIKey, sec.PendingConsentRotation != nil, cfg.LLM.Model, st.Consent)
			}
			if got := dk.keys[len(dk.keys)-1]; got != before.APIKey {
				t.Error("the server does not run on the previous key")
			}
			// The switch again, from the start.
			switchToFlash(t, home)
			if code, out, errOut := run(t, answers...); code != output.OK {
				t.Fatalf("the switch again: exit %d\n%s%s", code, out, errOut)
			}
			sec, _ = config.LoadSecrets(d.SecretsFile())
			if st, _ = state.Load(d.StateFile()); sec.APIKey == before.APIKey || st.Consent == nil || st.Consent.Model != "mistral-5-flash" {
				t.Errorf("the switch again did not rotate: %+v", st.Consent)
			}
		})
	}
}

// A recovery that cannot even read config.toml keeps the journal and names
// the command that retries it.
func TestRecoveryNamesItsCommandWhenTheConfigDoesNotLoad(t *testing.T) {
	home, _, previousCfg, _, previousConsent := previewRotationHost(t)
	nextCfg, nextConsent := previousCfg, previousConsent
	nextCfg.LLM.Model, nextConsent.Model, nextConsent.ConsentEpoch = "mistral-5-nano", "mistral-5-nano", "new-epoch"
	crashRotationAt(t, home, previousCfg, nextCfg, &nextConsent, consentpkg.PhaseConfig)
	d := pathsOf(home)
	if err := os.WriteFile(d.ConfigFile(), []byte("[llm\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := recoverPendingCommand(context.Background(), d, home, "test")
	if output.CodeOf(err) != output.Partial || !strings.Contains(err.Error(), consentRecoveryCommand) {
		t.Errorf("exit %d, %v", output.CodeOf(err), err)
	}
	if sec, _ := config.LoadSecrets(d.SecretsFile()); sec.PendingConsentRotation == nil {
		t.Error("the failed recovery cleared the journal")
	}
}

// writeLLMConfig never leaves a config.toml that does not load.
func TestWriteLLMConfigLeavesAFormItCannotEdit(t *testing.T) {
	home := devInstall(t, true)
	d := pathsOf(home)
	raw := "schema_version = 1\nllm = { provider = \"deepseek\", model = \"deepseek-flash\" }\n"
	if err := os.WriteFile(d.ConfigFile(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	err := writeLLMConfig(d.ConfigFile(), d, home, config.LLM{Provider: "openai", Model: "mistral-5-flash", Currency: "USD"})
	if err == nil || mustRead(t, d.ConfigFile()) != raw {
		t.Errorf("err %v, config:\n%s", err, mustRead(t, d.ConfigFile()))
	}
}

// A restored archive can bring another bank's server id: the same host's
// acknowledgment follows it, so a token can still be made.
func TestServerTokenFollowsARestoredServerID(t *testing.T) {
	home, _, _, _, _ := previewRotationHost(t)
	d := pathsOf(home)
	if code, _, errOut := run(t, "server", "token", "--out", filepath.Join(t.TempDir(), "a")); code != output.OK {
		t.Fatal(errOut)
	}
	rec, _ := setup.Load(d.SetupFile())
	if err := state.Update(d, "test", func(st *state.State) error {
		st.Consent.ServerID = "the-bank-before-the-restore"
		rec.ConfirmPreviewConsent(st.ConsentHostID, *st.Consent)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run(t, "server", "token", "--out", filepath.Join(t.TempDir(), "b")); code != output.OK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	st, _ := state.Load(d.StateFile())
	rec, _ = setup.Load(d.SetupFile())
	if st.Consent.ServerID == "the-bank-before-the-restore" || !rec.PreviewConsentConfirmed(st.ConsentHostID, *st.Consent) {
		t.Errorf("the acknowledgment did not follow the bank: %+v", st.Consent)
	}
}

// redact.Text masks the key a pending rotation keeps, as it does the
// current ones.
func TestTextRedactionCoversThePendingPreviousKey(t *testing.T) {
	home := isolate(t)
	sec := pendingTestSecrets()
	sec.PendingConsentRotation.PreviousAPIKey = "plain-previous-server-key"
	if err := config.UpdateSecrets(pathsOf(home).SecretsFile(), func(s *config.Secrets) error { *s = sec; return nil }); err != nil {
		t.Fatal(err)
	}
	redact.SetLocalSecrets(localSecretValues)
	t.Cleanup(func() { redact.SetLocalSecrets(nil) })
	if out, _ := redact.Text("leak plain-previous-server-key end"); strings.Contains(out, "plain-previous-server-key") {
		t.Errorf("the previous key stayed in %q", out)
	}
}

// An install older than the recorded scope: what its server files hold is
// what a failed rotation goes back to, never the new model on the old key.
func TestAFailedRotationGoesBackToTheDeployedModel(t *testing.T) {
	home, dk := deployedSmall4(t)
	d := pathsOf(home)
	if err := state.Update(d, "test", func(st *state.State) error { st.ServerLLM = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	before, _ := config.LoadSecrets(d.SecretsFile())
	dk.only = before.APIKey // the server never runs on another key
	switchToFlash(t, home)
	code, out, errOut := run(t, "setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json")
	if code == output.OK {
		t.Fatalf("the failed rotation passed\n%s%s", out, errOut)
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	sec, _ := config.LoadSecrets(d.SecretsFile())
	if err != nil || cfg.LLM.Model != "mistral-small-2603" || cfg.LLM.BaseURL != "https://api.mistral.ai/v1" || sec.APIKey != before.APIKey || sec.PendingConsentRotation != nil {
		t.Errorf("went back to %s (%s), key kept %v, pending %v, %v", cfg.LLM.Model, cfg.LLM.BaseURL, sec.APIKey == before.APIKey, sec.PendingConsentRotation != nil, err)
	}
	if env := mustRead(t, filepath.Join(composeDir(home), ".env")); strings.Contains(env, "mistral-5-flash") {
		t.Error("the server's files still name the new model")
	}
}
