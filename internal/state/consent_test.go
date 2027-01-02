package state

import (
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/consent"
)

func TestConsentHostIDBootstrapIsStableAndAdditive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.EnsureConsentHostID()
	if err != nil {
		t.Fatal(err)
	}
	rawID, err := hex.DecodeString(id)
	if err != nil || len(rawID) != 16 || s.ConsentHostID != id {
		t.Fatalf("host id %q is not 128-bit hex, state %+v", id, s)
	}
	if again, err := s.EnsureConsentHostID(); err != nil || again != id {
		t.Fatalf("host id changed on reuse: %q, %v", again, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the in-memory bootstrap wrote state before consent: %v", err)
	}
	var other State
	otherID, err := other.EnsureConsentHostID()
	if err != nil {
		t.Fatal(err)
	}
	if otherID == id {
		t.Error("two hosts received the same bootstrap id")
	}

	if err := Save(path, s); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"consent_host_id"`) != 1 {
		t.Fatalf("consent_host_id missing or repeated: %s", raw)
	}
	loaded, err := Load(path)
	if err != nil || loaded.ConsentHostID != id {
		t.Fatalf("host id did not round-trip: %+v, %v", loaded, err)
	}
}

func TestActiveConsentRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	want := &consent.Record{HostID: "host", ServerID: "server", Provider: "openai", Model: "mistral-5-flash", EndpointHost: "api.mistral.ai", TermsVersion: consent.PreviewTermsVersion, Kind: consent.PreviewKind, NoticeURL: consent.PreviewNoticeURL, ConsentEpoch: "epoch", Acknowledged: true}
	llm := &consent.LLMScope{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1", PriceInput: 0.21, Currency: "USD"}
	if err := Save(path, State{Consent: want, ServerLLM: llm}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"consent": {`) != 1 || !strings.Contains(string(raw), `"acknowledged": true`) {
		t.Fatalf("active consent missing or repeated: %s", raw)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Consent == nil || !got.Consent.SameScope(*want) || got.Consent.Acknowledged != want.Acknowledged {
		t.Fatalf("active consent did not round-trip: %+v", got.Consent)
	}
	if got.ServerLLM == nil || *got.ServerLLM != *llm {
		t.Fatalf("deployed LLM scope did not round-trip: %+v", got.ServerLLM)
	}
}
