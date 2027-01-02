package config

import "testing"

func TestMistralDisplayProvider(t *testing.T) {
	tests := []struct {
		name string
		llm  LLM
		want string
	}{
		{name: "Mistral endpoint", llm: LLM{Provider: "openai", Model: "gpt-6-luna", BaseURL: "https://api.mistral.ai/v1"}, want: "mistral"},
		{name: "normalized Mistral endpoint", llm: LLM{Provider: "openai", Model: "house-model", BaseURL: " HTTPS://API.MISTRAL.AI.:443/v1 "}, want: "mistral"},
		{name: "bare Mistral endpoint", llm: LLM{Provider: "openai", Model: "house-model", BaseURL: "api.mistral.ai/v1"}, want: "mistral"},
		{name: "remote model fallback without a base URL", llm: LLM{Provider: "openai", Model: "mistral-small-2603"}, want: "mistral"},
		{name: "future model prefix on a custom endpoint", llm: LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://llm.example.test/v1"}, want: "mistral"},
		{name: "custom OpenAI endpoint", llm: LLM{Provider: "openai", Model: "house-model", BaseURL: "https://llm.example.test/v1"}, want: "openai"},
		{name: "model prefix is case sensitive", llm: LLM{Provider: "openai", Model: "Mistral-small-2603"}, want: "openai"},
		{name: "another native provider is unchanged", llm: LLM{Provider: "anthropic", Model: "mistral-small-2603", BaseURL: "https://api.mistral.ai/v1"}, want: "anthropic"},
		{name: "empty config", llm: LLM{}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.llm.DisplayProvider(); got != tc.want {
				t.Errorf("DisplayProvider() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMistralEndpointHostNormalization(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: " HTTPS://API.MISTRAL.AI.:443/v1 ", want: "api.mistral.ai"},
		{raw: "api.mistral.ai/v1", want: "api.mistral.ai"},
		{raw: "https://api.mistral.ai:8443/v1", want: "api.mistral.ai"},
		{raw: "https://llm.example.test/v1", want: "llm.example.test"},
		{raw: "::bad", want: ""},
		{raw: "", want: ""},
	}
	for _, tc := range tests {
		if got := BaseURLHost(tc.raw); got != tc.want {
			t.Errorf("BaseURLHost(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestMistral5ModelCapabilities(t *testing.T) {
	for _, model := range []string{"mistral-5-flash", "mistral-5-0-flash", "mistral-5-nano", "mistral-5-0-nano"} {
		if !IsMistral5Model(model) {
			t.Errorf("%q is not recognized as Mistral 5", model)
		}
	}
	for _, model := range []string{"", "mistral-small-2603", "mistral-5", "mistral-5-flash-latest", "mistral-5-0-flash-extra", "mistral-5-nano-latest", "Mistral-5-flash", "gpt-6-luna"} {
		if IsMistral5Model(model) {
			t.Errorf("%q must not be recognized as Mistral 5", model)
		}
	}
}

func TestMistralReasoningEffortValidation(t *testing.T) {
	for _, model := range []string{"mistral-5-flash", "mistral-5-0-flash", "mistral-5-nano", "mistral-5-0-nano"} {
		for _, effort := range []string{"", "low", "high", "max"} {
			if err := ValidMistralReasoningEffort(model, effort); err != nil {
				t.Errorf("%s effort %q: %v", model, effort, err)
			}
		}
	}
	for _, tc := range []struct{ model, effort string }{
		{"mistral-small-2603", "low"},
		{"gpt-6-luna", "max"},
		{"mistral-5-flash", "medium"},
		{"mistral-5-flash", "LOW"},
		{"mistral-5-flash", " low"},
		{"mistral-5-flash-latest", "low"},
	} {
		if err := ValidMistralReasoningEffort(tc.model, tc.effort); err == nil {
			t.Errorf("%s effort %q was accepted", tc.model, tc.effort)
		}
	}
	for _, model := range []string{"mistral-small-2603", "gpt-6-luna", "mistral-5-flash-latest"} {
		if err := ValidMistralReasoningEffort(model, ""); err != nil {
			t.Errorf("empty effort on %s: %v", model, err)
		}
	}
}
