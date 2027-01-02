// Package consent holds the non-secret scope of a Public Preview
// acknowledgment. It imports neither config nor state, so setup records,
// host state and credential rotation can share one scope without a cycle.
package consent

import (
	"crypto/rand"
	"encoding/hex"
)

const (
	PreviewTermsVersion = "2027-01-01"
	PreviewKind         = "mistral-public-preview"
	PreviewNoticeURL    = "https://legal.mistral.ai/terms/commercial-terms-of-service/"
	PreviewLifecycleURL = "https://docs.mistral.ai/inference/model-lifecycle"
)

// Record is the complete non-secret scope of one acknowledgment. The
// acknowledgment bit is deliberately not part of SameScope: it says whether
// the user accepted this scope, not which scope was accepted.
type Record struct {
	HostID       string `toml:"host_id" json:"host_id"`
	ServerID     string `toml:"server_id,omitempty" json:"server_id,omitempty"`
	Provider     string `toml:"provider" json:"provider"`
	Model        string `toml:"model" json:"model"`
	EndpointHost string `toml:"endpoint_host" json:"endpoint_host"`
	TermsVersion string `toml:"terms_version" json:"terms_version"`
	Kind         string `toml:"kind" json:"kind"`
	NoticeURL    string `toml:"notice_url" json:"notice_url"`
	ConsentEpoch string `toml:"consent_epoch" json:"consent_epoch"`
	Acknowledged bool   `toml:"acknowledged" json:"acknowledged"`
}

// SameScope reports whether a and b are the same provider, model, endpoint,
// terms and credential epoch on the same host/server.
func (a Record) SameScope(b Record) bool {
	return a.HostID == b.HostID && a.ServerID == b.ServerID &&
		a.Provider == b.Provider && a.Model == b.Model &&
		a.EndpointHost == b.EndpointHost && a.TermsVersion == b.TermsVersion &&
		a.Kind == b.Kind && a.NoticeURL == b.NoticeURL &&
		a.ConsentEpoch == b.ConsentEpoch
}

func randomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// NewHostID returns a random local bootstrap id, stable once saved in state.
func NewHostID() (string, error) { return randomID() }

// NewConsentEpoch returns a random credential epoch of at least 128 bits.
// It is independent of every API key and of the bank's restore epoch.
func NewConsentEpoch() (string, error) { return randomID() }
