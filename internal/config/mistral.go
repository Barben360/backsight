package config

import (
	neturl "net/url"
	"strings"
)

// DisplayProvider is the provider name user-facing text should use. Mistral
// normalizes to native openai: the endpoint identifies a local configuration,
// and the model prefix identifies a remote client whose token carries no base
// URL. Other native providers keep their identity.
func (l LLM) DisplayProvider() string {
	if l.Provider == "openai" && (BaseURLHost(l.BaseURL) == "api.mistral.ai" || strings.HasPrefix(l.Model, "mistral-")) {
		return "mistral"
	}
	return l.Provider
}

// BaseURLHost is the comparison form of an endpoint host: lowercase, without
// a port or a final root dot. A bare host/path is accepted as a convenience.
func BaseURLHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := neturl.Parse(raw)
	if (err != nil || u.Hostname() == "") && !strings.Contains(raw, "://") {
		u, err = neturl.Parse("https://" + raw)
	}
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}
