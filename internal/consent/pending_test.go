package consent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func TestPendingRotationWireFormsHideThePreviousKeyOnlyFromJSON(t *testing.T) {
	id, err := NewRotationID()
	if err != nil || len(id) != 32 {
		t.Fatalf("rotation id %q, %v", id, err)
	}
	p := PendingRotation{
		ID: id, Phase: PhaseWriteAhead, PreviousAPIKey: "fake-previous-key",
		PreviousLLM:     LLMScope{Provider: "anthropic", Model: "claude-old", BaseURL: "https://old.example/v1"},
		NextLLM:         LLMScope{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1"},
		PreviousConsent: &Record{HostID: "host", Provider: "anthropic", Model: "claude-old", Acknowledged: true},
		NextConsent:     &Record{HostID: "host", Provider: "openai", Model: "mistral-5-flash", Acknowledged: true},
	}
	rawJSON, err := json.Marshal(p)
	if err != nil || strings.Contains(string(rawJSON), p.PreviousAPIKey) {
		t.Fatalf("JSON leaked the previous key: %s, %v", rawJSON, err)
	}
	rawTOML, err := toml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pending", "previous_api_key", "previous_llm", "next_llm", "previous_consent", "next_consent", "host_id", "fake-previous-key"} {
		if want == "pending" {
			continue
		}
		if !strings.Contains(string(rawTOML), want) {
			t.Errorf("TOML lacks %q:\n%s", want, rawTOML)
		}
	}
	var round PendingRotation
	if err := toml.Unmarshal(rawTOML, &round); err != nil {
		t.Fatal(err)
	}
	if round.ID != p.ID || round.Phase != p.Phase || round.PreviousAPIKey != p.PreviousAPIKey || round.PreviousLLM != p.PreviousLLM || round.NextLLM != p.NextLLM ||
		round.PreviousConsent == nil || round.NextConsent == nil || !round.PreviousConsent.SameScope(*p.PreviousConsent) || !round.NextConsent.SameScope(*p.NextConsent) {
		t.Errorf("TOML round trip drifted: %+v", round)
	}
}
