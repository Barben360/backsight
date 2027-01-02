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
	"github.com/Barben360/backsight/internal/server"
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
	t.Helper()
	replaceConfigText(t, home, `model = "mistral-small-2603"`, `model = "mistral-5-flash"`)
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

// Each part of the scope, changed by hand or by a new backsight, asks for the
// terms again and gives the server another key and epoch, which locks out
// every client that joined under the old one.
func TestEachScopeChangeAsksAgainAndRotates(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, home string){
		"endpoint": func(t *testing.T, home string) {
			replaceConfigText(t, home, `base_url = "https://api.mistral.ai/v1"`, `base_url = "https://gateway.example.test/v1"`)
		},
		"native provider": func(t *testing.T, home string) {
			replaceConfigText(t, home, `provider = "openai"`, `provider = "litellm"`)
		},
		"terms version": func(t *testing.T, home string) { // what an older backsight recorded
			d := pathsOf(home)
			rec, _ := setup.Load(d.SetupFile())
			if err := state.Update(d, "test", func(st *state.State) error {
				st.Consent.TermsVersion = "2026-06-01"
				rec.ConfirmPreviewConsent(st.ConsentHostID, *st.Consent)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := rec.Save(d.SetupFile()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, _ := deployedSmall4(t)
			d := pathsOf(home)
			switchToFlash(t, home)
			answers := []string{"setup", "--answer", "consent=yes", "--non-interactive", "--json"}
			acked := append(slices.Clone(answers), "--answer", "ack_preview=yes")
			if code, out, errOut := run(t, acked...); code != output.OK {
				t.Fatalf("into Flash: exit %d\n%s%s", code, out, errOut)
			}
			before, _ := config.LoadSecrets(d.SecretsFile())
			was, _ := state.Load(d.StateFile())
			change(t, home)
			if code, out, errOut := run(t, "server", "token", "--out", filepath.Join(t.TempDir(), "tok")); code == output.OK {
				t.Errorf("a token was made on the old acknowledgment\n%s%s", out, errOut)
			}
			if code, out, errOut := run(t, answers...); code != output.NeedsUser || !strings.Contains(out+errOut, "ack_preview") {
				t.Fatalf("not asked again: exit %d\n%s%s", code, out, errOut)
			}
			t.Setenv("LLM", "fakellmkey") // another endpoint or provider: its key is confirmed too
			if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
				t.Fatal(errOut)
			}
			if code, out, errOut := run(t, acked...); code != output.OK {
				t.Fatalf("accepted again: exit %d\n%s%s", code, out, errOut)
			}
			after, _ := config.LoadSecrets(d.SecretsFile())
			st, _ := state.Load(d.StateFile())
			if after.APIKey == before.APIKey || after.PendingConsentRotation != nil || st.Consent == nil || st.Consent.ConsentEpoch == was.Consent.ConsentEpoch {
				t.Errorf("key changed %v, pending %v, consent %+v", after.APIKey != before.APIKey, after.PendingConsentRotation != nil, st.Consent)
			}
			cfg, _ := config.Load(d.ConfigFile(), d, home)
			if err := requireConsentState(d, cfg, after); err != nil {
				t.Errorf("the new scope is not active: %v", err)
			}
		})
	}
}

func replaceConfigText(t *testing.T, home, from, to string) {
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

// The key change locks the other PCs out: whoever switches the model is told,
// by setup and by server install, when the server is open to them.
func TestAConsentRotationTellsTheOtherPCsToJoinAgain(t *testing.T) {
	for _, command := range []string{"setup", "server install"} {
		for _, private := range []bool{true, false} {
			home, _ := deployedSmall4(t)
			switchToFlash(t, home)
			if private {
				path := pathsOf(home).ConfigFile()
				if err := os.WriteFile(path, []byte(mustRead(t, path)+"\n[network]\nexposure = \"private\"\nbind_ip = \"192.168.1.10\"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json"}
			if command == "server install" {
				args = []string{"server", "install", "--answer", "ack_preview=yes", "--json"}
			}
			code, out, errOut := run(t, args...)
			if code != output.OK {
				t.Fatalf("%s: exit %d\n%s%s", command, code, out, errOut)
			}
			if told := strings.Contains(out, "every other PC") && strings.Contains(out, "backsight server token"); told != private {
				t.Errorf("%s, open to other PCs %v: told %v\n%s", command, private, told, out)
			}
			code, out, _ = run(t, args...)
			if code != output.OK || strings.Contains(out, "every other PC") {
				t.Errorf("%s again, nothing rotated: exit %d\n%s", command, code, out)
			}
		}
	}
}

// The one who carries a Preview token is told what the other PC needs.
func TestTokenTextNamesWhatAPreviewTokenNeeds(t *testing.T) {
	previewRotationHost(t)
	code, out, errOut := run(t, "server", "token", "--out", filepath.Join(t.TempDir(), "a"))
	if code != output.OK || !strings.Contains(out, "v"+server.Mistral5MinVersion) || !strings.Contains(out, "Public Preview") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

// A rotation that fails gives back the key and nothing else: config.toml
// stays byte for byte, on a server whose model was edited since its install
// too. Nobody here uses a Preview model.
func TestFailedPlainRotationLeavesConfigAlone(t *testing.T) {
	for _, edited := range []bool{false, true} {
		t.Run("model edited and deployed "+strconv.FormatBool(edited), func(t *testing.T) {
			home, _, dk := tokenHost(t)
			d := pathsOf(home)
			if code, out, errOut := run(t, "server", "render"); code != output.OK {
				t.Fatalf("render: %d %s%s", code, out, errOut)
			}
			if edited {
				cfg, _ := config.Load(d.ConfigFile(), d, home)
				if err := state.Update(d, "test", func(st *state.State) error { s := llmScopeOf(cfg.LLM); st.ServerLLM = &s; return nil }); err != nil {
					t.Fatal(err)
				}
				replaceConfigText(t, home, `model = "test-model"`, `model = "other-model"`)
				if code, out, errOut := run(t, "server", "start"); code != output.OK {
					t.Fatalf("start: %d %s%s", code, out, errOut)
				}
			}
			before := mustRead(t, d.ConfigFile())
			old, _ := config.LoadSecrets(d.SecretsFile())
			dk.only = old.APIKey
			code, out, errOut := run(t, "server", "token", "--rotate", "--out", filepath.Join(t.TempDir(), "tok"))
			if code != output.RolledBack {
				t.Fatalf("exit %d, want a rollback\n%s%s", code, out, errOut)
			}
			if after := mustRead(t, d.ConfigFile()); after != before {
				t.Errorf("config.toml changed:\n--- before\n%s\n--- after\n%s", before, after)
			}
			if sec, _ := config.LoadSecrets(d.SecretsFile()); sec.APIKey != old.APIKey || sec.PendingConsentRotation != nil {
				t.Error("the previous key is not back")
			}
			if strings.Contains(out+errOut, "consent") {
				t.Errorf("an ordinary rotation talks of consent:\n%s%s", out, errOut)
			}
		})
	}
}

// A switch to a Preview model that fails goes back to what the server last
// ran, not to what it was installed with, and keeps the user's prices.
func TestFailedSwitchRestoresTheModelLastDeployed(t *testing.T) {
	home, dk := deployedSmall4(t)
	d := pathsOf(home)
	replaceConfigText(t, home, `model = "mistral-small-2603"`, "model = \"mistral-medium-2604\"\nprice_input = 0.5")
	if code, out, errOut := run(t, "server", "start"); code != output.OK {
		t.Fatalf("start: exit %d\n%s%s", code, out, errOut)
	}
	before := mustRead(t, d.ConfigFile())
	replaceConfigText(t, home, `model = "mistral-medium-2604"`, `model = "mistral-5-flash"`)
	old, _ := config.LoadSecrets(d.SecretsFile())
	dk.only = old.APIKey
	code, out, errOut := run(t, "setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json")
	if code == output.OK {
		t.Fatalf("the switch passed on a server that refuses the new key\n%s%s", out, errOut)
	}
	if after := mustRead(t, d.ConfigFile()); after != before {
		t.Errorf("config.toml is not what was deployed:\n--- deployed\n%s\n--- after\n%s", before, after)
	}
	if env := mustRead(t, filepath.Join(d.Data, "server", ".env")); !strings.Contains(env, "mistral-medium-2604") {
		t.Errorf("the server does not run its last model:\n%s", env)
	}
}

// The documented switch is an edit of [llm]: the keys setup does not ask
// for (the reasoning effort, the prices) go along.
func TestSwitchToPreviewKeepsTheRestOfLLM(t *testing.T) {
	for name, extra := range map[string]string{"effort": `reasoning_effort = "high"`, "price": "price_input = 0.5"} {
		t.Run(name, func(t *testing.T) {
			home, _ := deployedSmall4(t)
			d := pathsOf(home)
			replaceConfigText(t, home, `model = "mistral-small-2603"`, "model = \"mistral-5-flash\"\n"+extra)
			code, out, errOut := run(t, "setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive", "--json")
			if code != output.OK {
				t.Fatalf("exit %d\n%s%s", code, out, errOut)
			}
			st, _ := state.Load(d.StateFile())
			if raw := mustRead(t, d.ConfigFile()); !strings.Contains(raw, extra) || !strings.Contains(raw, "mistral-5-flash") || st.Consent == nil || st.Consent.Model != "mistral-5-flash" {
				t.Errorf("consent %+v, config:\n%s", st.Consent, raw)
			}
		})
	}
}
