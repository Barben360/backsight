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
