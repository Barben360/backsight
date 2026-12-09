package config

import (
	"slices"
	"strings"
	"testing"
)

// recall.date_tiebreak and recall.prompt_skip_kinds: the tie-break on and
// the skip off by default (an empty list, not unset), each
// switched off by its zero value, out of range or unknown values refused
// with their key.
func TestRankingKeys(t *testing.T) {
	def := Default(dirs, "/home/u").Recall
	if def.DateTiebreak != 0.01 || def.PromptSkipKinds == nil || len(def.PromptSkipKinds) != 0 {
		t.Errorf("defaults %v %#v, want 0.01 []", def.DateTiebreak, def.PromptSkipKinds)
	}
	cfg, err := Load(write(t, "schema_version = 1\n[recall]\ndate_tiebreak = 0\nprompt_skip_kinds = []\n"), dirs, "/home/u")
	if err != nil || cfg.Recall.DateTiebreak != 0 || len(cfg.Recall.PromptSkipKinds) != 0 {
		t.Errorf("off: %v %v %v", err, cfg.Recall.DateTiebreak, cfg.Recall.PromptSkipKinds)
	}
	cfg, err = Load(write(t, "schema_version = 1\n[recall]\ndate_tiebreak = 0.03\nprompt_skip_kinds = [\"state\", \"lesson\"]\n"), dirs, "/home/u")
	if err != nil || cfg.Recall.DateTiebreak != 0.03 || !slices.Equal(cfg.Recall.PromptSkipKinds, []string{"state", "lesson"}) {
		t.Errorf("set: %v %v %v", err, cfg.Recall.DateTiebreak, cfg.Recall.PromptSkipKinds)
	}
	for _, c := range []struct {
		name string
		edit func(*Config)
		key  string
	}{
		{"negative margin", func(c *Config) { c.Recall.DateTiebreak = -0.01 }, "recall.date_tiebreak"},
		{"margin over 1", func(c *Config) { c.Recall.DateTiebreak = 1.5 }, "recall.date_tiebreak"},
		{"unknown kind", func(c *Config) { c.Recall.PromptSkipKinds = []string{"state", "stat"} }, "recall.prompt_skip_kinds"},
		{"empty kind", func(c *Config) { c.Recall.PromptSkipKinds = []string{""} }, "recall.prompt_skip_kinds"},
	} {
		cfg := Default(dirs, "/home/u")
		c.edit(&cfg)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s: %v, want a refusal naming %s", c.name, err, c.key)
		}
	}
	// Every kind the bank knows is accepted.
	cfg = Default(dirs, "/home/u")
	cfg.Recall.PromptSkipKinds = slices.Clone(MemoryKinds)
	if err := cfg.Validate(); err != nil {
		t.Errorf("every kind: %v", err)
	}
}
