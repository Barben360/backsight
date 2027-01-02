package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
)

// Low-entropy fake values: secret scanners must not flag this file.
const secretsTOML = `api_key = "fakevalue1"
ui_key = "fakevalue2"
db_password = "fakevalue3"
llm_api_key = "fakevalue4"
backup_identity = "fakevalue5"
`

func writeSecrets(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secrets.toml")
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // umask may have narrowed it
		t.Fatal(err)
	}
	return p
}

func TestLoadSecrets(t *testing.T) {
	s, err := LoadSecrets(writeSecrets(t, secretsTOML, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if s.APIKey != "fakevalue1" || s.UIKey != "fakevalue2" || s.DBPassword != "fakevalue3" || s.LLMAPIKey != "fakevalue4" || s.BackupIdentity != "fakevalue5" {
		t.Errorf("fields not loaded: %v", s.Names())
	}
}

func TestLoadSecretsRefusesReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes only")
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o644} {
		_, err := LoadSecrets(writeSecrets(t, secretsTOML, mode))
		if err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %o: want a refusal with the fix, got %v", mode, err)
		}
	}
}

func TestLoadSecretsRefusesUnknownKey(t *testing.T) {
	_, err := LoadSecrets(writeSecrets(t, "api_kee = \"x\"\n", 0o600))
	if err == nil || !strings.Contains(err.Error(), "api_kee") {
		t.Errorf("got %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "\"x\"") {
		t.Errorf("a decode error must not echo values: %v", err)
	}
}

// Secrets must never reach a log, a terminal or a JSON report.
func TestSecretsNeverPrinted(t *testing.T) {
	s, err := LoadSecrets(writeSecrets(t, secretsTOML, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	js, _ := json.Marshal(s)
	jsPtr, _ := json.Marshal(&s)
	outs := []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s", s, s, s, s), fmt.Sprintf("%+v", &s), string(js), string(jsPtr)}
	for _, out := range outs {
		if strings.Contains(out, "fakevalue") {
			t.Errorf("secret leaked: %s", out)
		}
	}
	if !strings.Contains(string(js), "api_key") {
		t.Errorf("JSON should still list which secrets are set: %s", js)
	}
}

func TestSecretsNames(t *testing.T) {
	s := Secrets{APIKey: "a", LLMAPIKey: "b"}
	got := s.Names()
	if got["api_key"] != true || got["llm_api_key"] != true || got["ui_key"] != false || len(got) != 5 {
		t.Errorf("%v", got)
	}
}

func TestLoadSecretsMissingIsNotExist(t *testing.T) {
	if _, err := LoadSecrets(filepath.Join(t.TempDir(), "secrets.toml")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("want fs.ErrNotExist, got %v", err)
	}
}

// Decode errors can quote the offending value; none may reach the message.
func TestLoadSecretsErrorsNeverEchoValues(t *testing.T) {
	for name, content := range map[string]string{
		"unterminated": "api_key = \"fakevalue7\n",
		"type":         "api_key = [\"fakevalue7\"]\n",
		"bare value":   "api_key = fakevalue7\n",
	} {
		_, err := LoadSecrets(writeSecrets(t, content, 0o600))
		if err == nil || strings.Contains(err.Error(), "fakevalue7") || !strings.Contains(err.Error(), "secrets.toml") {
			t.Errorf("%s: want an error naming the file without the value, got %v", name, err)
		}
	}
}

func TestUpdateSecretsCreatesWith0600AndRoundTrips(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c", "secrets.toml")
	if err := UpdateSecrets(p, func(s *Secrets) error { return s.Set("llm_api_key", "fakevalue9") }); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %o", fi.Mode().Perm())
		}
	}
	s, err := LoadSecrets(p)
	if err != nil || s.LLMAPIKey != "fakevalue9" || s.APIKey != "" {
		t.Errorf("%v %v", s.Names(), err)
	}
	// A second update keeps the first value.
	if err := UpdateSecrets(p, func(s *Secrets) error { return s.Set("ui_key", "fakevalue8") }); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadSecrets(p); s.LLMAPIKey != "fakevalue9" || s.UIKey != "fakevalue8" {
		t.Errorf("%v", s.Names())
	}
}

func TestUpdateSecretsCallbackErrorWritesNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secrets.toml")
	if err := UpdateSecrets(p, func(s *Secrets) error { return s.Set("nope", "x") }); err == nil {
		t.Fatal("unknown name accepted")
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("file written despite the error")
	}
}

// The rewrite that changes the backup key (decision 0097) first copies the
// file byte for byte beside it, private, then replaces it atomically; a
// copy already there, a callback error or a change made meanwhile leaves
// secrets.toml as it was.
func TestUpdateSecretsWithCopy(t *testing.T) {
	const before = "# my note\napi_key = \"fakevalue1\"\nbackup_identity = \"fakevalue5\"\n"
	setID := func(s *Secrets) error { return s.Set("backup_identity", "fakevalue6\nfakevalue5") }

	p := writeSecrets(t, before, 0o600)
	cp := p + ".bak-20261210T120000Z"
	if err := UpdateSecretsWithCopy(p, cp, setID); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(cp); string(raw) != before {
		t.Errorf("copy %q, want the bytes before", raw)
	}
	if fi, err := os.Stat(cp); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("copy mode: %v %v", fi, err)
	}
	if s, err := LoadSecrets(p); err != nil || s.BackupIdentity != "fakevalue6\nfakevalue5" || s.APIKey != "fakevalue1" {
		t.Errorf("after: %v %v", s.BackupIdentity, err)
	}
	if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 2 {
		t.Errorf("left beside it: %v", ents)
	}

	// A copy already at that path is never overwritten, and nothing changes.
	p = writeSecrets(t, before, 0o600)
	cp = p + ".bak-20261210T120000Z"
	_ = os.WriteFile(cp, []byte("older copy"), 0o600)
	if err := UpdateSecretsWithCopy(p, cp, setID); err == nil {
		t.Error("an existing copy was overwritten")
	}
	if raw, _ := os.ReadFile(cp); string(raw) != "older copy" {
		t.Errorf("the existing copy changed: %q", raw)
	}
	if raw, _ := os.ReadFile(p); string(raw) != before {
		t.Errorf("secrets.toml changed without its copy: %q", raw)
	}

	// Another command writes secrets.toml meanwhile: its write stays, no
	// copy is left.
	p = writeSecrets(t, before, 0o600)
	cp = p + ".bak-20261210T120000Z"
	const theirs = "api_key = \"fakevalue9\"\n"
	err := UpdateSecretsWithCopy(p, cp, func(s *Secrets) error {
		if err := os.WriteFile(p, []byte(theirs), 0o600); err != nil {
			t.Fatal(err)
		}
		return setID(s)
	})
	if !errors.Is(err, fsutil.ErrConflict) {
		t.Errorf("a concurrent change: %v", err)
	}
	if raw, _ := os.ReadFile(p); string(raw) != theirs {
		t.Errorf("the other write was lost: %q", raw)
	}
	if _, err := os.Stat(cp); err == nil {
		t.Error("a copy was left for a write that did not happen")
	}

	// Changed between the start and the copy: no copy of bytes that are
	// not the ones the write would replace.
	p = writeSecrets(t, before, 0o600)
	cp = p + ".bak-20261210T120000Z"
	copied := false
	afterSecretsCopy = func(string) { copied = true }
	err = UpdateSecretsWithCopy(p, cp, func(s *Secrets) error {
		_ = os.WriteFile(p, []byte(theirs), 0o600)
		return setID(s)
	})
	afterSecretsCopy = nil
	if !errors.Is(err, fsutil.ErrConflict) || copied {
		t.Errorf("changed before the copy: %v, a copy made: %v", err, copied)
	}

	// Changed between the copy and the write: the write is refused, the
	// other write stays, and the copy of a write that did not happen goes.
	p = writeSecrets(t, before, 0o600)
	cp = p + ".bak-20261210T120000Z"
	afterSecretsCopy = func(c string) {
		if raw, _ := os.ReadFile(c); string(raw) != before {
			t.Errorf("copy %q", raw)
		}
		_ = os.WriteFile(p, []byte(theirs), 0o600)
	}
	err = UpdateSecretsWithCopy(p, cp, setID)
	afterSecretsCopy = nil
	if !errors.Is(err, fsutil.ErrConflict) {
		t.Errorf("changed after the copy: %v", err)
	}
	if raw, _ := os.ReadFile(p); string(raw) != theirs {
		t.Errorf("the other write was lost: %q", raw)
	}
	if _, err := os.Stat(cp); err == nil {
		t.Error("the copy of a write that did not happen was kept")
	}

	// The callback refuses: nothing written, no copy.
	p = writeSecrets(t, before, 0o600)
	cp = p + ".bak-20261210T120000Z"
	if err := UpdateSecretsWithCopy(p, cp, func(*Secrets) error { return errors.New("nothing to do") }); err == nil {
		t.Error("the callback's error was lost")
	}
	if _, err := os.Stat(cp); err == nil {
		t.Error("a copy without a write")
	}
	if raw, _ := os.ReadFile(p); string(raw) != before {
		t.Errorf("changed: %q", raw)
	}
}

func TestUpdateSecretsRefusesUnsafeExistingFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	p := writeSecrets(t, secretsTOML, 0o644)
	if err := UpdateSecrets(p, func(s *Secrets) error { return s.Set("ui_key", "x") }); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("got %v", err)
	}
}

func TestSetRefusesEmptyAndUnknown(t *testing.T) {
	var s Secrets
	if err := s.Set("api_key", ""); err == nil {
		t.Error("empty value accepted")
	}
	if err := s.Set("password", "x"); err == nil || !strings.Contains(err.Error(), "llm_api_key") {
		t.Errorf("an unknown name must list the valid ones, got %v", err)
	}
}

func TestGenerateMissing(t *testing.T) {
	s := Secrets{UIKey: "keep"}
	got := GenerateMissing(&s)
	if strings.Join(got, ",") != "api_key,db_password" || s.UIKey != "keep" || s.LLMAPIKey != "" {
		t.Errorf("generated %v: %v", got, s.Names())
	}
	if len(s.APIKey) != 43 || s.APIKey == s.DBPassword || strings.ContainsAny(s.APIKey, "+/=") {
		t.Errorf("want two distinct 32-byte base64url values, got lengths %d", len(s.APIKey))
	}
	if again := GenerateMissing(&s); len(again) != 0 {
		t.Errorf("second run generated %v", again)
	}
}

func TestDBPasswordMustBeURLSafe(t *testing.T) {
	var s Secrets
	for _, bad := range []string{"short", "has space in it here", "p@ss/word-longer-than-16"} {
		if err := s.Set("db_password", bad); err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if err := s.Set("db_password", "abcdefgh_ijklm-nop"); err != nil {
		t.Error(err)
	}
}

func TestRequiredSecrets(t *testing.T) {
	cfg := Default(dirs, "/home/u")
	if r := RequiredSecrets(cfg); !r["api_key"] || !r["ui_key"] || !r["db_password"] || !r["llm_api_key"] || r["backup_identity"] {
		t.Errorf("local deepseek: %v", r)
	}
	cfg.LLM.Provider = "ollama"
	if RequiredSecrets(cfg)["llm_api_key"] {
		t.Error("ollama needs no key")
	}
	cfg.Server.Mode = "remote"
	if r := RequiredSecrets(cfg); !r["api_key"] || r["ui_key"] || r["db_password"] || r["llm_api_key"] {
		t.Errorf("remote client: %v", r)
	}
}

func TestPendingConsentRotationRoundTripAndRedaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets.toml")
	previous := "fake-previous-server-key"
	pending := &consent.PendingRotation{ID: "rotation", Phase: consent.PhaseWriteAhead, PreviousAPIKey: previous,
		PreviousLLM: consent.LLMScope{Provider: "anthropic", Model: "claude-old", BaseURL: "https://old.example/v1", Currency: "USD"},
		NextLLM:     consent.LLMScope{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1", Currency: "USD"},
		NextConsent: &consent.Record{HostID: "host", Provider: "openai", Model: "mistral-5-flash", Acknowledged: true}}
	if err := UpdateSecrets(path, func(s *Secrets) error {
		*s = Secrets{APIKey: "fake-current", UIKey: "fake-ui", DBPassword: "fake-db", LLMAPIKey: "fake-llm", BackupIdentity: "fake-backup", PendingConsentRotation: pending}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pending_consent_rotation", "previous_api_key", "previous_llm", "next_llm", "next_consent", previous} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("secrets.toml lacks %q:\n%s", want, raw)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("secrets.toml mode %o", fi.Mode().Perm())
		}
	}
	loaded, err := LoadSecrets(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.PendingConsentRotation == nil || loaded.PendingConsentRotation.PreviousAPIKey != previous || loaded.PendingConsentRotation.NextLLM != pending.NextLLM || loaded.PendingConsentRotation.NextConsent == nil {
		t.Fatalf("pending rotation did not round-trip: %+v", loaded.PendingConsentRotation)
	}
	jsonOut, _ := json.Marshal(loaded)
	for _, out := range []string{fmt.Sprint(loaded), fmt.Sprintf("%#v", loaded), string(jsonOut)} {
		if strings.Contains(out, previous) || strings.Contains(out, "fake-current") {
			t.Errorf("format/JSON leaked a key: %s", out)
		}
	}
	values := loaded.RedactValues()
	for _, want := range []string{"fake-current", "fake-ui", "fake-db", "fake-llm", "fake-backup", previous} {
		if !slices.Contains(values, want) {
			t.Errorf("RedactValues lacks %q: %q", want, values)
		}
	}
}
