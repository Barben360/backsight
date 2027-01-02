package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/paths"
)

// SetLLM edits the [llm] values alone: comments, other tables and keys that
// already hold their value stay byte for byte, whatever form the header has.
func TestSetLLMEditsOnlyTheValuesThatChange(t *testing.T) {
	next := LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1", ReasoningEffort: "low", PriceInput: 1, PriceOutput: 0.6, Currency: "USD"}
	for name, raw := range map[string]string{
		"plain header":     "# mine\n[llm]\nprovider = \"deepseek\" # cheap\nmodel = \"deepseek-flash\"\n\n[server]\nui_port = 19999\n",
		"commented header": "[llm] # my provider\nprovider = \"deepseek\"\n\n[server]\nui_port = 19999\n",
		"spaced header":    "[ llm ]\nprovider = \"deepseek\"\n\n[server]\nui_port = 19999\n",
		"no table":         "[server]\nui_port = 19999\n",
		"empty":            "",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			d := paths.Dirs{Config: filepath.Join(root, "config"), Data: filepath.Join(root, "data"), State: filepath.Join(root, "state")}
			out, err := SetLLM([]byte(raw), next)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := Parse(out, "config.toml", d, t.TempDir())
			if err != nil || cfg.LLM != next {
				t.Fatalf("LLM %+v, %v\n%s", cfg.LLM, err, out)
			}
			for _, keep := range []string{"# mine", "# cheap", "# my provider", "ui_port = 19999"} {
				if strings.Contains(raw, keep) && !strings.Contains(string(out), keep) {
					t.Errorf("lost %q:\n%s", keep, out)
				}
			}
			again, err := SetLLM(out, next)
			if err != nil || string(again) != string(out) {
				t.Errorf("a second edit changed the file: %v\n%s", err, again)
			}
			// Back to a scope without effort, price nor base URL.
			back := LLM{Provider: "deepseek", Model: "deepseek-flash", Currency: "USD"}
			restored, err := SetLLM(out, back)
			if err != nil {
				t.Fatal(err)
			}
			if cfg, err := Parse(restored, "config.toml", d, t.TempDir()); err != nil || cfg.LLM != back {
				t.Errorf("restored LLM %+v, %v\n%s", cfg.LLM, err, restored)
			}
		})
	}
}

// A default the file does not spell out is not written: the file of a user
// who only named a model stays theirs, byte for byte.
func TestSetLLMLeavesDefaultsUnwritten(t *testing.T) {
	raw := "[llm]\nmodel = \"deepseek-flash\"\n"
	out, err := SetLLM([]byte(raw), LLM{Provider: "deepseek", Model: "deepseek-flash", Currency: "USD"})
	if err != nil || string(out) != raw {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestSetLLMRefusesAFormItCannotEdit(t *testing.T) {
	for _, raw := range []string{"llm = { provider = \"deepseek\" }\n", "llm.provider = \"deepseek\"\n"} {
		if out, err := SetLLM([]byte(raw), LLM{Provider: "openai", Model: "mistral-5-flash", Currency: "USD"}); err == nil {
			t.Errorf("%q was edited into:\n%s", raw, out)
		}
	}
}
