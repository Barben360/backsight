package token

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The key is assembled at runtime so the file holds no scannable secret.
var key = "k3y-" + strings.Repeat("Zx9Qw", 8)

func full() Token {
	return Token{
		URL: "http://100.64.0.7:8888", Bank: "work", APIKey: key,
		UIURL: "http://100.64.0.7:9999", HindsightVersion: "0.4.2",
		ServerID: "0b6f1c1e-5b0e-4f4e-9d0c-2b8f3c5a7e11",
		LLM: LLM{Provider: "openai", Model: "gpt-x", Currency: "USD",
			PriceInput: 1.5, PriceCached: 0.25, PriceOutput: 6},
	}
}

func enc(json string) string { return Prefix + base64.RawURLEncoding.EncodeToString([]byte(json)) }

func TestRoundTrip(t *testing.T) {
	want := full()
	s := Encode(want)
	if !strings.HasPrefix(s, "bst1.") {
		t.Fatalf("no prefix: %q", s)
	}
	got, err := Decode(s)
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if got, err = Decode("\n  " + s + " \n"); err != nil || got != want {
		t.Fatalf("surrounding whitespace: %+v, %v", got, err)
	}
}

func TestDecodeRefusals(t *testing.T) {
	ok := `{"url":"http://h:1","bank":"b","api_key":"` + key + `","server_id":"id"}`
	cases := map[string]string{
		"wrong prefix":     "bst3." + base64.RawURLEncoding.EncodeToString([]byte(ok)),
		"bad base64":       Prefix + "!!!not-base64!!!" + key,
		"not json":         enc("hello " + key),
		"missing url":      enc(`{"bank":"b","api_key":"` + key + `","server_id":"id"}`),
		"missing bank":     enc(`{"url":"http://h:1","api_key":"` + key + `","server_id":"id"}`),
		"missing api_key":  enc(`{"url":"http://h:1","bank":"b","server_id":"id"}`),
		"missing id":       enc(`{"url":"http://h:1","bank":"b","api_key":"` + key + `"}`),
		"ftp url":          enc(`{"url":"ftp://h:1","bank":"b","api_key":"` + key + `","server_id":"id"}`),
		"url without host": enc(`{"url":"http://","bank":"b","api_key":"` + key + `","server_id":"id"}`),
		"empty":            "",
	}
	if _, err := Decode(enc(ok[:0] + ok)); err != nil {
		t.Fatalf("control token refused: %v", err)
	}
	for name, in := range cases {
		_, err := Decode(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		msg := err.Error()
		if strings.Contains(msg, key) || (in != "" && strings.Contains(msg, strings.TrimPrefix(in, Prefix))) || (in != "" && strings.Contains(msg, in)) {
			t.Errorf("%s: error quotes the input or key: %q", name, msg)
		}
	}
}

func TestNeverPrintsTheKey(t *testing.T) {
	tok := full()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d"} {
		for _, v := range []any{tok, &tok} {
			if out := fmt.Sprintf(verb, v); strings.Contains(out, key) {
				t.Errorf("%s leaks the key: %q", verb, out)
			}
		}
	}
	if got, want := tok.String(), "token for http://100.64.0.7:8888 bank work server "+tok.ServerID; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if out := fmt.Sprint(tok); out != tok.String() {
		t.Errorf("Sprint = %q", out)
	}
}

func TestJSONNeverCarriesTheKey(t *testing.T) {
	tok := full()
	holder := struct{ Conn Token }{tok}
	for name, v := range map[string]any{"token": tok, "pointer": &tok, "holder": holder} {
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), key) {
			t.Errorf("%s: %s, %v", name, raw, err)
		}
	}
	if got, err := Decode(Encode(tok)); err != nil || got != tok {
		t.Fatalf("round trip lost the key: %+v, %v", got, err)
	}
}

func TestDecodeRefusesUserinfo(t *testing.T) {
	tk := full()
	tk.URL = "http://u:pw@10.0.0.2:8888"
	_, err := Decode(Encode(tk))
	if err == nil {
		t.Fatal("a url with credentials was accepted")
	}
	if !strings.Contains(err.Error(), "must not carry credentials") || strings.Contains(err.Error(), "pw") || strings.Contains(err.Error(), "u:") {
		t.Errorf("err = %q", err)
	}
}

// preview is full with the consent a Public Preview host's token carries.
func preview() Token {
	t := full()
	t.LLM.Model = "mistral-5-flash"
	t.Consent = &ConsentMetadata{ConsentEpoch: strings.Repeat("0123abcd", 4), TermsVersion: "2027-01-01",
		Kind: "mistral-public-preview", NoticeURL: "https://legal.example.test/terms/"}
	return t
}

func TestRoundTripWithConsent(t *testing.T) {
	want := preview()
	s := Encode(want)
	if !strings.HasPrefix(s, PrefixV2) {
		t.Fatalf("no %s prefix", PrefixV2)
	}
	got, err := Decode(" " + s + "\n")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v (%+v), %v", got, got.Consent, err)
	}
	// Without consent, the bytes are what every released client reads.
	plain := full()
	if s := Encode(plain); s != enc(`{"url":"http://100.64.0.7:8888","bank":"work","api_key":"`+key+`","ui_url":"http://100.64.0.7:9999","hindsight_version":"0.4.2","server_id":"0b6f1c1e-5b0e-4f4e-9d0c-2b8f3c5a7e11","llm":{"provider":"openai","model":"gpt-x","currency":"USD","price_input":1.5,"price_cached":0.25,"price_output":6}}`) {
		t.Error("the bst1 bytes changed")
	}
}

// A bst1 token never carries consent: dropping it would join without asking.
func TestDecodeRefusesConsentUnderTheOrdinaryPrefix(t *testing.T) {
	v2 := Encode(preview())
	if _, err := Decode(Prefix + strings.TrimPrefix(v2, PrefixV2)); err == nil || !strings.Contains(err.Error(), "consent") || strings.Contains(err.Error(), key) {
		t.Errorf("a bst1 token carrying consent: %v", err)
	}
}

func TestDecodeRefusesIncompleteConsent(t *testing.T) {
	for name, edit := range map[string]func(*Token){
		"no consent":          func(t *Token) { t.Consent = nil },
		"no epoch":            func(t *Token) { t.Consent.ConsentEpoch = "" },
		"short epoch":         func(t *Token) { t.Consent.ConsentEpoch = "0123abcd" },
		"epoch not hex":       func(t *Token) { t.Consent.ConsentEpoch = strings.Repeat("xyz!", 8) },
		"no terms version":    func(t *Token) { t.Consent.TermsVersion = "" },
		"terms not a date":    func(t *Token) { t.Consent.TermsVersion = "soon\x1b[31m" },
		"no kind":             func(t *Token) { t.Consent.Kind = "" },
		"no notice":           func(t *Token) { t.Consent.NoticeURL = "" },
		"notice not https":    func(t *Token) { t.Consent.NoticeURL = "http://legal.example.test/" },
		"notice with user":    func(t *Token) { t.Consent.NoticeURL = "https://u:pw@legal.example.test/" },
		"notice without host": func(t *Token) { t.Consent.NoticeURL = "https:///terms" },
		"no api key":          func(t *Token) { t.APIKey = "" },
		"bad server url":      func(t *Token) { t.URL = "ftp://h:1" },
	} {
		tok := preview()
		edit(&tok)
		raw, _ := json.Marshal(wire(tok))
		in := PrefixV2 + base64.RawURLEncoding.EncodeToString(raw)
		_, err := Decode(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if msg := err.Error(); strings.Contains(msg, key) || strings.Contains(msg, in) || strings.Contains(msg, "u:pw") || strings.Contains(msg, "\x1b") {
			t.Errorf("%s: the error quotes the token: %q", name, msg)
		}
	}
}
