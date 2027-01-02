package token

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const testConsentEpoch = "0123456789abcdef0123456789abcdef"

func consentFull() Token {
	t := full()
	t.Consent = &ConsentMetadata{
		ConsentEpoch: testConsentEpoch,
		TermsVersion: "2027-01-01",
		Kind:         "mistral-public-preview",
		NoticeURL:    "https://legal.mistral.ai/terms/commercial-terms-of-service/",
	}
	return t
}

func TestRoundTripNilConsentEncodingIsByteIdentical(t *testing.T) {
	legacy := `{"url":"http://100.64.0.7:8888","bank":"work","api_key":"` + key + `","ui_url":"http://100.64.0.7:9999","hindsight_version":"0.4.2","server_id":"0b6f1c1e-5b0e-4f4e-9d0c-2b8f3c5a7e11","llm":{"provider":"openai","model":"gpt-x","currency":"USD","price_input":1.5,"price_cached":0.25,"price_output":6}}`
	if got, want := Encode(full()), enc(legacy); got != want {
		t.Fatalf("nil-consent encoding changed:\n got %q\nwant %q", got, want)
	}
}

func TestRoundTripConsentWireMetadata(t *testing.T) {
	want := consentFull()
	encoded := Encode(want)
	if !strings.HasPrefix(encoded, PrefixV2) {
		t.Fatalf("consent token has no %q prefix", PrefixV2)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encoded, PrefixV2))
	if err != nil {
		t.Fatal(err)
	}
	var w wire
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	if got := Token(w); !reflect.DeepEqual(got, want) {
		t.Fatalf("wire round trip:\n got %+v\nwant %+v", got, want)
	}
	var doc struct {
		Consent map[string]string `json:"consent"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	wantMetadata := map[string]string{
		"consent_epoch": testConsentEpoch,
		"terms_version": "2027-01-01",
		"kind":          "mistral-public-preview",
		"notice_url":    "https://legal.mistral.ai/terms/commercial-terms-of-service/",
	}
	if !reflect.DeepEqual(doc.Consent, wantMetadata) {
		t.Errorf("consent metadata %v, want exactly %v", doc.Consent, wantMetadata)
	}
	metadata, _ := json.Marshal(doc.Consent)
	if strings.Contains(string(metadata), key) {
		t.Errorf("consent metadata carries the API key: %s", metadata)
	}
}

func TestDecodeLegacyRejectsConsentV2(t *testing.T) {
	encoded := Encode(consentFull())
	_, err := decodeV1(encoded)
	if err == nil {
		t.Fatal("the bst1-only decoder accepted bst2")
	}
	for _, secret := range []string{key, testConsentEpoch, encoded} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("decode error quotes secret input: %q", err)
		}
	}
}

func TestNeverPrintsConsentTokenKey(t *testing.T) {
	tok := consentFull()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d"} {
		for _, v := range []any{tok, &tok} {
			if out := fmt.Sprintf(verb, v); strings.Contains(out, key) {
				t.Errorf("%s leaks the key: %q", verb, out)
			}
		}
	}
	tok.Consent.ConsentEpoch = "short"
	if _, err := Decode(Encode(tok)); err == nil || strings.Contains(err.Error(), key) {
		t.Errorf("decode error leaks the key: %v", err)
	}
}

func TestJSONNeverCarriesConsentTokenKey(t *testing.T) {
	tok := consentFull()
	holder := struct{ Conn Token }{tok}
	for name, v := range map[string]any{"token": tok, "pointer": &tok, "holder": holder} {
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), key) || strings.Contains(string(raw), testConsentEpoch) {
			t.Errorf("%s: %s, %v", name, raw, err)
		}
	}
}
