// Package token is the connection token: what a client PC needs to join a
// server. It holds the API key, so it never prints it (every fmt verb shows
// the safe summary) and its decode errors never quote the input.
package token

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Prefix starts the token of an ordinary host, which every released client
// reads. PrefixV2 starts one that carries a consent the client must ask for:
// a client that knows only Prefix refuses it.
const (
	Prefix   = "bst1."
	PrefixV2 = "bst2."
)

// LLM is the server's LLM provider, kept for cost estimates on a client.
type LLM struct {
	Provider    string  `json:"provider"`
	Model       string  `json:"model"`
	Currency    string  `json:"currency"`
	PriceInput  float64 `json:"price_input"`
	PriceCached float64 `json:"price_cached"`
	PriceOutput float64 `json:"price_output"`
}

// ConsentMetadata is the non-secret Public Preview scope a v2 token carries.
// It never contains the base URL, the user's acknowledgment or key material.
type ConsentMetadata struct {
	ConsentEpoch string `json:"consent_epoch"`
	TermsVersion string `json:"terms_version"`
	Kind         string `json:"kind"`
	NoticeURL    string `json:"notice_url"`
}

// Token is what a client PC needs to join a server.
type Token struct {
	URL              string           `json:"url"`
	Bank             string           `json:"bank"`
	APIKey           string           `json:"api_key"`
	UIURL            string           `json:"ui_url,omitempty"`
	HindsightVersion string           `json:"hindsight_version,omitempty"`
	ServerID         string           `json:"server_id"`
	LLM              LLM              `json:"llm"`
	Consent          *ConsentMetadata `json:"consent,omitempty"`
}

// String names the server, never the key.
func (t Token) String() string {
	return fmt.Sprintf("token for %s bank %s server %s", t.URL, t.Bank, t.ServerID)
}

// Format makes every fmt verb print String.
func (t Token) Format(f fmt.State, _ rune) { _, _ = fmt.Fprint(f, t.String()) }

// MarshalJSON writes the summary, never the key: a Token in any JSON output
// stays safe. Encode and Decode use wire, which keeps the key.
func (t Token) MarshalJSON() ([]byte, error) { return json.Marshal(t.String()) }

// wire is Token's encoded form, without Token's methods.
type wire Token

// Encode renders t as base64url JSON. Nil consent keeps the legacy bytes;
// consent metadata selects PrefixV2.
func Encode(t Token) string {
	prefix := Prefix
	if t.Consent != nil {
		prefix = PrefixV2
	}
	raw, _ := json.Marshal(wire(t)) // plain strings and numbers: cannot fail
	return prefix + base64.RawURLEncoding.EncodeToString(raw)
}

// Decode parses an encoded token, spaces and newlines around it ignored.
// Its errors say what is wrong, never the input or the key.
func Decode(s string) (Token, error) {
	if strings.HasPrefix(strings.TrimSpace(s), PrefixV2) {
		return decodeV2(s)
	}
	return decodeV1(s)
}

// decodeV1 reads an ordinary host's token. One that carries consent is
// refused: dropping it would join the host without asking.
func decodeV1(s string) (Token, error) {
	t, err := decodeBody(s, Prefix)
	if err == nil && t.Consent != nil {
		return Token{}, errors.New("connection token carries a consent its format does not allow: make a new one on the server's host")
	}
	if err != nil {
		return Token{}, err
	}
	return t, nil
}

// decodeV2 reads the token of a host whose terms the client must accept: the
// consent must be whole.
func decodeV2(s string) (Token, error) {
	t, err := decodeBody(s, PrefixV2)
	if err != nil {
		return Token{}, err
	}
	c := t.Consent
	if c == nil {
		return Token{}, errors.New("connection token has no consent terms")
	}
	u, err := url.Parse(c.NoticeURL)
	switch {
	case !epochRE.MatchString(c.ConsentEpoch):
		return Token{}, errors.New("connection token has no valid consent epoch")
	case !termsRE.MatchString(c.TermsVersion):
		return Token{}, errors.New("connection token has no valid terms version")
	case !kindRE.MatchString(c.Kind):
		return Token{}, errors.New("connection token has no valid consent kind")
	case err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || !printable(c.NoticeURL):
		return Token{}, errors.New("connection token's terms notice is not an https address")
	}
	return t, nil
}

var (
	epochRE = regexp.MustCompile(`^[0-9a-f]{32,128}$`)
	termsRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	kindRE  = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
)

// printable: shown at a terminal as it is.
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

func decodeBody(s, prefix string) (Token, error) {
	body, ok := strings.CutPrefix(strings.TrimSpace(s), prefix)
	if !ok {
		return Token{}, errors.New("not a backsight connection token (it starts with " + Prefix + " or " + PrefixV2 + "), or one made by a newer backsight: update this PC")
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return Token{}, errors.New("connection token is damaged (invalid base64)")
	}
	var w wire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Token{}, errors.New("connection token is damaged (invalid content)")
	}
	t := Token(w)
	for _, f := range []struct{ name, value string }{{"url", t.URL}, {"bank", t.Bank}, {"api_key", t.APIKey}, {"server_id", t.ServerID}} {
		if f.value == "" {
			return Token{}, fmt.Errorf("connection token has no %s", f.name)
		}
	}
	if u, err := url.Parse(t.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Token{}, errors.New("connection token url is not an http(s) address")
	}
	if u, _ := url.Parse(t.URL); u.User != nil {
		return Token{}, errors.New("connection token url must not carry credentials")
	}
	return t, nil
}
