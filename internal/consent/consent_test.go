package consent

import (
	"encoding/hex"
	"testing"
)

func TestConsentIDsAreRandom128BitHex(t *testing.T) {
	for name, newID := range map[string]func() (string, error){"host": NewHostID, "epoch": NewConsentEpoch} {
		id, err := newID()
		if err != nil {
			t.Fatalf("%s id: %v", name, err)
		}
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 16 || len(id) != 32 {
			t.Errorf("%s id %q is not 128-bit lowercase hex", name, id)
		}
		again, err := newID()
		if err != nil {
			t.Fatal(err)
		}
		if again == id {
			t.Errorf("%s id was not random: %q", name, id)
		}
	}
}

func TestRecordSameScopeComparesEveryScopeField(t *testing.T) {
	base := Record{HostID: "host", ServerID: "server", Provider: "openai", Model: "mistral-5-flash",
		EndpointHost: "api.mistral.ai", TermsVersion: PreviewTermsVersion, Kind: PreviewKind,
		NoticeURL: PreviewNoticeURL, ConsentEpoch: "epoch", Acknowledged: true}
	if !base.SameScope(base) {
		t.Fatal("a record does not match itself")
	}
	for name, change := range map[string]func(*Record){
		"host":     func(r *Record) { r.HostID = "other" },
		"server":   func(r *Record) { r.ServerID = "other" },
		"provider": func(r *Record) { r.Provider = "anthropic" },
		"model":    func(r *Record) { r.Model = "mistral-5-nano" },
		"endpoint": func(r *Record) { r.EndpointHost = "llm.example.test" },
		"terms":    func(r *Record) { r.TermsVersion = "older" },
		"kind":     func(r *Record) { r.Kind = "other" },
		"notice":   func(r *Record) { r.NoticeURL = "https://example.test/other" },
		"epoch":    func(r *Record) { r.ConsentEpoch = "other" },
	} {
		got := base
		change(&got)
		if base.SameScope(got) {
			t.Errorf("%s change kept the same scope", name)
		}
	}
	got := base
	got.Acknowledged = false
	if !base.SameScope(got) {
		t.Error("the acknowledgment bit is not a scope field")
	}
}
