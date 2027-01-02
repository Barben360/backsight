package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

func withStdin(t *testing.T, content string) {
	t.Helper()
	old, oldTTY := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(content), func() bool { return false }
	t.Cleanup(func() { stdin, stdinIsTerminal = old, oldTTY })
}

func secretsFile(home string) string {
	return filepath.Join(home, "backsight", "config", "secrets.toml")
}

func TestSecretSetFromPipe(t *testing.T) {
	home := isolate(t)
	withStdin(t, "fakevalue1\nsecond line ignored\n")
	code, out, errOut := run(t, "secret", "set", "llm_api_key")
	if code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if strings.Contains(out+errOut, "fakevalue1") {
		t.Error("value echoed")
	}
	s, err := config.LoadSecrets(secretsFile(home))
	if err != nil || s.LLMAPIKey != "fakevalue1" {
		t.Errorf("%v %v", s.Names(), err)
	}
}

func TestSecretSetFromEnvAndFile(t *testing.T) {
	home := isolate(t)
	t.Setenv("MY_KEY", " fakevalue2\n")
	if code, out, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "MY_KEY"); code != output.OK {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	f := filepath.Join(home, "key.txt")
	_ = os.WriteFile(f, []byte("fakevalue3\n"), 0o600)
	if code, _, errOut := run(t, "secret", "set", "ui_key", "--from-file", f); code != output.OK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	s, _ := config.LoadSecrets(secretsFile(home))
	if s.LLMAPIKey != "fakevalue2" || s.UIKey != "fakevalue3" {
		t.Errorf("%v", s.Names())
	}
}

func TestSecretSetRefusals(t *testing.T) {
	home := isolate(t)
	keyFile := filepath.Join(home, "key.txt")
	_ = os.WriteFile(keyFile, []byte("fakevalue4\n"), 0o600)
	cases := map[string][]string{
		"unknown name":   {"secret", "set", "password", "--from-env", "HOME"},
		"unset env":      {"secret", "set", "llm_api_key", "--from-env", "BACKSIGHT_NO_SUCH_VAR"},
		"both sources":   {"secret", "set", "llm_api_key", "--from-env", "HOME", "--from-file", keyFile},
		"missing name":   {"secret", "set"},
		"value argument": {"secret", "set", "llm_api_key", "fakevalue4"},
	}
	for name, args := range cases {
		withStdin(t, "")
		code, out, errOut := run(t, args...)
		if code == output.OK || strings.Contains(out+errOut, "fakevalue4") {
			t.Errorf("%s: exit %d, out %q err %q", name, code, out, errOut)
		}
	}
	for _, args := range [][]string{{"secret", "set"}, {"secret", "set", "llm_api_key", "fakevalue4"}, {"secret", "set", "password", "--from-env", "HOME"}} {
		if code, _, _ := run(t, args...); code != output.Usage {
			t.Errorf("%v: exit %d, want %d", args, code, output.Usage)
		}
	}
	withStdin(t, "\n")
	if code, _, _ := run(t, "secret", "set", "llm_api_key"); code == output.OK {
		t.Error("an empty value from stdin was accepted")
	}
}

// Claude Code's `!` gives the command no terminal and an empty stdin: the
// error says there was no prompt and where to run it instead (issue 59).
func TestSecretSetWithoutATerminalSaysWhy(t *testing.T) {
	home := isolate(t)
	withStdin(t, "")
	code, out, errOut := run(t, "secret", "set", "llm_api_key", "--json")
	if code != output.NeedsUser || !strings.Contains(out+errOut, "no terminal to prompt in") || !strings.Contains(out+errOut, `"run_as_user"`) {
		t.Errorf("exit %d\n%s\n%s", code, out, errOut)
	}
	if sec, _ := config.LoadSecrets(secretsFile(home)); sec.LLMAPIKey != "" {
		t.Error("something was saved")
	}
	// A pipe that carries a value still works.
	withStdin(t, "fakevalue6\n")
	if code, _, errOut := run(t, "secret", "set", "llm_api_key"); code != output.OK {
		t.Errorf("pipe: exit %d %s", code, errOut)
	}
}

func TestSecretListNeverShowsValues(t *testing.T) {
	home := isolate(t)
	_ = config.UpdateSecrets(secretsFile(home), func(s *config.Secrets) error { return s.Set("api_key", "fakevalue5") })
	code, out, _ := run(t, "secret", "list", "--json")
	var env struct {
		Data []struct {
			Name     string `json:"name"`
			Set      bool   `json:"set"`
			Required bool   `json:"required"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || code != output.OK {
		t.Fatalf("exit %d: %v\n%s", code, err, out)
	}
	got := map[string][2]bool{}
	for _, d := range env.Data {
		got[d.Name] = [2]bool{d.Set, d.Required}
	}
	if len(got) != 5 || got["api_key"] != [2]bool{true, true} || got["llm_api_key"] != [2]bool{false, true} ||
		got["backup_identity"] != [2]bool{false, false} || strings.Contains(out, "fakevalue5") {
		t.Errorf("%s", out)
	}
	_, text, _ := run(t, "secret", "list")
	if !strings.Contains(text, "llm_api_key      not set (required)") || strings.Contains(text, "fakevalue5") {
		t.Errorf("%q", text)
	}
}

func TestSecretListExposesOnlyTheCurrentPreviewScope(t *testing.T) {
	home := isolate(t)
	d := pathsOf(home)
	writeConfig := func(model string) {
		t.Helper()
		raw := "[server]\nurl = \"http://127.0.0.1:18888\"\nui_port = 19999\n[llm]\nprovider = \"openai\"\nmodel = \"" + model + "\"\nbase_url = \"https://api.mistral.ai/v1\"\n"
		if err := os.MkdirAll(filepath.Dir(d.ConfigFile()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d.ConfigFile(), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig("mistral-5-flash")
	st := state.State{SchemaVersion: state.SchemaVersion}
	hostID, err := st.EnsureConsentHostID()
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Save(d.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	rec := &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	rec.ConfirmPreviewConsent(hostID, setup.NewPreviewScope("openai", "mistral-5-flash", "https://api.mistral.ai/v1", hostID, "", "epoch-1"))
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}

	read := func() (bool, bool, consentpkg.Record) {
		t.Helper()
		code, out, errOut := run(t, "secret", "list", "--json")
		if code != output.OK {
			t.Fatalf("exit %d\n%s%s", code, out, errOut)
		}
		var env struct {
			Data []struct {
				Name             string             `json:"name"`
				PreviewRequired  bool               `json:"preview_required"`
				PreviewConfirmed bool               `json:"preview_confirmed"`
				PreviewScope     *consentpkg.Record `json:"preview_scope"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatal(err)
		}
		for _, entry := range env.Data {
			if entry.Name == "llm_api_key" {
				if entry.PreviewScope == nil {
					return entry.PreviewRequired, entry.PreviewConfirmed, consentpkg.Record{}
				}
				return entry.PreviewRequired, entry.PreviewConfirmed, *entry.PreviewScope
			}
		}
		t.Fatal("secret list has no llm_api_key entry")
		return false, false, consentpkg.Record{}
	}
	required, confirmed, scope := read()
	if !required || !confirmed || scope.Model != "mistral-5-flash" || scope.ConsentEpoch != "epoch-1" || scope.Acknowledged {
		t.Errorf("current acknowledged scope: required %v, confirmed %v, scope %+v", required, confirmed, scope)
	}

	writeConfig("mistral-5-nano")
	required, confirmed, scope = read()
	if !required || confirmed || scope.Model != "mistral-5-nano" || scope.ConsentEpoch != "epoch-1" {
		t.Errorf("a hand-edited model did not invalidate the probe: required %v, confirmed %v, scope %+v", required, confirmed, scope)
	}
}

// A keyless provider does not require an LLM key.
func TestSecretListFollowsTheProvider(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	_ = os.WriteFile(cfg, []byte("[server]\nurl = \"http://127.0.0.1:18888\"\nui_port = 19999\n[llm]\nprovider = \"ollama\"\nmodel = \"qwen3:8b\"\n"), 0o600)
	_, text, _ := run(t, "secret", "list")
	if !strings.Contains(text, "llm_api_key      not set\n") {
		t.Errorf("%s", text)
	}
}

func TestSecretSetRefusesAnEmptyValue(t *testing.T) {
	isolate(t)
	withStdin(t, "\n")
	if code, _, _ := run(t, "secret", "set", "llm_api_key"); code != output.Usage {
		t.Errorf("exit %d", code)
	}
}

// backup_identity is a list of keys, the older ones reading older
// backups: secret set, which keeps one line and replaces the list without
// a copy, refuses it and names backup identity import.
func TestSecretSetRefusesTheBackupIdentity(t *testing.T) {
	home := isolate(t)
	const keys = "backup_identity = \"fakevalue6\\nfakevalue5\"\n"
	_ = os.MkdirAll(filepath.Dir(secretsFile(home)), 0o700)
	_ = os.WriteFile(secretsFile(home), []byte(keys), 0o600)
	f := filepath.Join(home, "key.txt")
	_ = os.WriteFile(f, []byte("fakevalue7\n"), 0o600)
	for _, args := range [][]string{{"secret", "set", "backup_identity"}, {"secret", "set", "backup_identity", "--from-file", f}} {
		withStdin(t, "fakevalue7\nfakevalue8\n")
		code, out, errOut := run(t, args...)
		if code != output.Usage || !strings.Contains(errOut, "backsight backup identity import") || strings.Contains(out+errOut, "fakevalue7") {
			t.Errorf("%v: exit %d %q", args, code, errOut)
		}
		if raw, _ := os.ReadFile(secretsFile(home)); string(raw) != keys {
			t.Errorf("%v: secrets.toml changed: %q", args, raw)
		}
	}
}

func TestSecretSetCreatesOnlyACurrentScopeRecord(t *testing.T) {
	home, f := setupMachine(t)
	cfg := pathsOf(home).ConfigFile()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	rawConfig := []byte("schema_version = 1\n[server]\nurl = \"http://127.0.0.1:18888\"\nui_port = 19999\n[llm]\nprovider = \"openai\"\nmodel = \"mistral-small-2603\"\nbase_url = \"https://api.mistral.ai/v1\"\n")
	if err := os.WriteFile(cfg, rawConfig, 0o600); err != nil {
		t.Fatal(err)
	}
	withStdin(t, "fake-scope-key\n")
	code, out, errOut := run(t, "secret", "set", "llm_api_key")
	if code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	rec, err := setup.Load(pathsOf(home).SetupFile())
	if err != nil || rec == nil {
		t.Fatalf("setup record: %+v %v", rec, err)
	}
	if !rec.Finished || len(rec.Answers) != 0 || len(rec.Steps) != 0 || !rec.Undo.Empty() || rec.Undo.CreatedConfig || len(rec.Undo.Retention) != 0 {
		t.Errorf("secret set created setup work: %+v", rec)
	}
	if !rec.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") || rec.LLMKeyConfirmed("openai", "https://api.mistral.ai/v1") {
		t.Errorf("wrong key scope: %+v", rec.LLMKey)
	}
	rawRecord, _ := os.ReadFile(pathsOf(home).SetupFile())
	if strings.Contains(out+errOut+string(rawRecord), "fake-scope-key") {
		t.Error("the key or a key fingerprint reached output or setup.json")
	}

	f.calls = nil
	code, out, errOut = run(t, "setup", "--resume", "--non-interactive", "--json")
	if code != output.Usage || !strings.Contains(out+errOut, "no setup run") || len(f.calls) != 0 {
		t.Errorf("the scope record became resumable: exit %d calls %v\n%s%s", code, f.calls, out, errOut)
	}
	code, out, errOut = run(t, "setup", "--undo", "--json")
	if code != output.OK || !strings.Contains(out+errOut, "setup changed nothing") {
		t.Errorf("the scope record became undoable: exit %d\n%s%s", code, out, errOut)
	}
}

func TestSecretSetConfirmsScopeOnAnExistingRun(t *testing.T) {
	home, _ := setupMachine(t)
	rec := &setup.Record{SchemaVersion: setup.RecordVersion, Run: "existing-run", Answers: map[string]string{"provider": "openai"},
		Steps: []setup.Step{{Name: "config", Status: "done"}}, Undo: setup.Undo{CreatedConfig: true}}
	rec.ConfirmLLMKey("openai", "")
	if err := rec.Save(pathsOf(home).SetupFile()); err != nil {
		t.Fatal(err)
	}
	cfg := pathsOf(home).ConfigFile()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("schema_version = 1\n[server]\nurl = \"http://127.0.0.1:18888\"\nui_port = 19999\n[llm]\nprovider = \"openai\"\nmodel = \"mistral-small-2603\"\nbase_url = \"https://api.mistral.ai/v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withStdin(t, "fake-replacement-key\n")
	code, out, errOut := run(t, "secret", "set", "llm_api_key", "--json")
	if code != output.OK || !strings.Contains(out, setupResume) {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	got, err := setup.Load(pathsOf(home).SetupFile())
	if err != nil || got == nil {
		t.Fatalf("setup record: %+v %v", got, err)
	}
	if got.Run != "existing-run" || got.Answers["provider"] != "openai" || len(got.Steps) != 1 || !got.Undo.CreatedConfig || got.Finished {
		t.Errorf("secret set replaced the existing run: %+v", got)
	}
	if !got.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") || got.LLMKeyConfirmed("openai", "") {
		t.Errorf("the changed scope was not reconfirmed: %+v", got.LLMKey)
	}
	if strings.Contains(out+errOut, "fake-replacement-key") {
		t.Error("the replacement key reached output")
	}
}

func TestSecretSetScopeList(t *testing.T) {
	home, _ := setupMachine(t)
	withLLMKey(t, home)
	cfg := pathsOf(home).ConfigFile()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("schema_version = 1\n[server]\nurl = \"http://127.0.0.1:18888\"\nui_port = 19999\n[llm]\nprovider = \"openai\"\nmodel = \"mistral-small-2603\"\nbase_url = \"https://api.mistral.ai/v1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	rec.ConfirmLLMKey("mistral", "https://api.mistral.ai/v1")
	if err := rec.Save(pathsOf(home).SetupFile()); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, "secret", "list", "--json")
	if code != output.OK {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	var envelope struct {
		Data []secretState `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &envelope); err != nil {
		t.Fatal(err)
	}
	for _, state := range envelope.Data {
		if state.Name != "llm_api_key" {
			continue
		}
		if !state.ScopeRecorded || !state.ScopeConfirmed || state.ScopeSHA256 != setup.LLMKeyScope("mistral", "https://api.mistral.ai/v1") || state.CurrentAnswerID != "mistral" {
			t.Errorf("scope probe = %+v", state)
		}
		if strings.Contains(out+errOut, "fakellmkey") {
			t.Error("the scope probe exposed the key")
		}
		return
	}
	t.Fatal("secret list has no llm_api_key entry")
}
