package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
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
