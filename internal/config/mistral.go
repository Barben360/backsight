package config

import (
	"fmt"
	neturl "net/url"
	"strings"
)

// IsMistral5Model reports whether model is one of the exactly recognized
// Mistral 5 ids. Near misses and aliases stay ordinary models: silently
// giving them Mistral 5 settings could change their request semantics.
func IsMistral5Model(model string) bool {
	switch model {
	case "mistral-5-flash", "mistral-5-0-flash", "mistral-5-nano", "mistral-5-0-nano":
		return true
	}
	return false
}

// ValidMistralReasoningEffort validates the optional native reasoning effort.
// Empty is valid for every model and means that no override is rendered.
func ValidMistralReasoningEffort(model, effort string) error {
	if effort == "" {
		return nil
	}
	if !IsMistral5Model(model) {
		return fmt.Errorf("%q requires a recognized Mistral 5 model, got %q", effort, model)
	}
	switch effort {
	case "low", "high", "max":
		return nil
	}
	return fmt.Errorf("%q must be low, high or max", effort)
}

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
