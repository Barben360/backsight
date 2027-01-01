package setup

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Barben360/backsight/internal/config"
)

func TestRecordLLMKeyScopeAndConfirmation(t *testing.T) {
	const mistralScope = "d072e77aa395ab52f32367e180cab1f6fc0aed40da630791a878f9d6eaffc40c"
	if got := LLMKeyScope("mistral", "https://api.mistral.ai/v1"); got != mistralScope {
		t.Fatalf("LLMKeyScope(Mistral) = %q, want the hand-computed %q", got, mistralScope)
	}
	if got := LLMKeyScope("mistral", "https://API.MISTRAL.AI.:443/v1"); got != mistralScope {
		t.Errorf("equivalent endpoint changed the scope: %q", got)
	}
	if got := LLMKeyScope("openai", "https://api.mistral.ai/v1"); got == mistralScope {
		t.Error("Mistral and OpenAI share a scope despite different setup identities")
	}
	if got := LLMKeyScope("mistral", "https://llm.example.test/v1"); got == mistralScope {
		t.Error("an endpoint-host change kept the old scope")
	}

	small := config.LLM{Provider: "openai", Model: "mistral-small-2603", BaseURL: "https://api.mistral.ai/v1"}
	nano := small
	nano.Model = "mistral-5-nano"
	smallID, smallHost := IdentityForConfig(small)
	nanoID, nanoHost := IdentityForConfig(nano)
	if LLMKeyScope(smallID, smallHost) != LLMKeyScope(nanoID, nanoHost) {
		t.Error("a model-only change altered the key scope")
	}

	var missing *Record
	if missing.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Error("a missing record confirmed a key scope")
	}
	legacy := &Record{}
	if legacy.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Error("a legacy record without llm_key confirmed a key scope")
	}
	legacy.LLMKey = &LLMKeyConfirmation{ScopeSHA256: mistralScope, Confirmed: false}
	if legacy.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Error("an explicitly unconfirmed scope passed")
	}
	legacy.ConfirmLLMKey("mistral", "https://api.mistral.ai/v1")
	if !legacy.LLMKeyConfirmed("mistral", "https://api.mistral.ai/v1") {
		t.Error("the current confirmed scope did not pass")
	}
	if legacy.LLMKeyConfirmed("openai", "https://api.mistral.ai/v1") || legacy.LLMKeyConfirmed("mistral", "https://llm.example.test/v1") {
		t.Error("a different provider identity or endpoint host passed")
	}
}

func TestRecordLegacyShapeRoundTripPreservesUnknownFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "setup.json")
	legacy := []byte(`{
  "schema_version": 1,
  "run": "legacy",
  "started_at": "2027-01-01T00:00:00Z",
  "answers": {},
  "steps": [],
  "undo": {},
  "finished": false,
  "future_field": {"keep": true}
}
`)
	if err := os.WriteFile(path, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rec.ConfirmLLMKey("mistral", "https://api.mistral.ai/v1")
	if err := rec.Save(path); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(saved, &fields); err != nil {
		t.Fatal(err)
	}
	var future struct {
		Keep bool `json:"keep"`
	}
	if raw, ok := fields["future_field"]; !ok || json.Unmarshal(raw, &future) != nil || !future.Keep {
		t.Errorf("the unknown field did not survive: %s", saved)
	}
	var key LLMKeyConfirmation
	if raw, ok := fields["llm_key"]; !ok || json.Unmarshal(raw, &key) != nil || !key.Confirmed || key.ScopeSHA256 == "" {
		t.Errorf("llm_key did not survive: %s", saved)
	}
	for _, key := range []string{"schema_version", "run", "started_at", "answers", "steps", "undo", "finished", "llm_key"} {
		if n := bytes.Count(saved, []byte(`"`+key+`"`)); n != 1 {
			t.Errorf("known key %q appears %d times, want once: %s", key, n, saved)
		}
	}
}
