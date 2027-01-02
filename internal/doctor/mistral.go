package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/supervise"
)

var mistralTemperatureKeys = []string{
	"HINDSIGHT_API_LLM_TEMPERATURE",
	"HINDSIGHT_API_LLM_TEMPERATURE_VERIFICATION",
	"HINDSIGHT_API_LLM_TEMPERATURE_RETAIN",
	"HINDSIGHT_API_LLM_TEMPERATURE_REFLECT",
	"HINDSIGHT_API_LLM_TEMPERATURE_CONSOLIDATION",
	"HINDSIGHT_API_LLM_TEMPERATURE_MENTAL_MODEL_REFRESH",
}

const mistralReasoningKey = "HINDSIGHT_API_LLM_REASONING_EFFORT"

// checkMistral reads the generated environment and, on Docker, the user's
// Compose override. It names conflicting keys without printing their values:
// an environment file holds secrets, and even these values are not needed to
// fix the conflict. Doctor never edits either file.
func checkMistral(cfg config.Config) Check {
	c := Check{ID: "mistral"}
	if cfg.Server.Mode != "local" || !config.IsMistral5Model(cfg.LLM.Model) {
		c.Status, c.Summary = Info, "not used by this configuration"
		return c
	}
	native := cfg.RuntimeKind() == "native"
	envFile := filepath.Join(cfg.Server.ComposeDir, ".env")
	if native {
		envFile = (server.Native{Cfg: cfg}).EnvFile()
	}
	raw, err := os.ReadFile(envFile)
	if errors.Is(err, fs.ErrNotExist) {
		c.Status, c.Summary = Info, "the Mistral Public Preview environment is not rendered yet"
		c.Fix = "run backsight server render, then backsight server start"
		return c
	}
	if err != nil {
		c.Status, c.Summary = Error, "cannot read the Mistral Public Preview environment"
		c.Detail, c.Fix = err.Error(), "run backsight server render, then backsight server start"
		return c
	}
	values := map[string][]string{}
	for _, kv := range supervise.ParseEnv(raw) {
		key, value, _ := strings.Cut(kv, "=")
		values[key] = append(values[key], value)
	}
	var conflicts, fixes []string
	generatedConflict := false
	for _, key := range mistralTemperatureKeys {
		got := values[key]
		if len(got) != 1 || got[0] != "none" {
			conflicts = append(conflicts, fmt.Sprintf("%s: %s must be none", envFile, key))
			generatedConflict = true
		}
	}
	reasoning := values[mistralReasoningKey]
	if cfg.LLM.ReasoningEffort == "" {
		if len(reasoning) != 0 {
			conflicts = append(conflicts, fmt.Sprintf("%s: %s must be omitted while llm.reasoning_effort is empty", envFile, mistralReasoningKey))
			generatedConflict = true
		}
	} else if len(reasoning) != 1 || reasoning[0] != cfg.LLM.ReasoningEffort {
		conflicts = append(conflicts, fmt.Sprintf("%s: %s must match llm.reasoning_effort", envFile, mistralReasoningKey))
		generatedConflict = true
	}
	if generatedConflict {
		fixes = append(fixes, "run backsight server render, then backsight server start")
	}

	if !native {
		overrideFile := filepath.Join(cfg.Server.ComposeDir, "compose.override.yaml")
		override, err := os.ReadFile(overrideFile)
		switch {
		case err == nil:
			overrideConflict := false
			for _, key := range mistralTemperatureKeys {
				if value, ok := mistralOverrideValue(override, key); ok && value != "none" {
					conflicts = append(conflicts, fmt.Sprintf("%s: %s must be none", overrideFile, key))
					overrideConflict = true
				}
			}
			if value, ok := mistralOverrideValue(override, mistralReasoningKey); ok && value != cfg.LLM.ReasoningEffort {
				conflicts = append(conflicts, fmt.Sprintf("%s: %s must match llm.reasoning_effort (empty means omit it)", overrideFile, mistralReasoningKey))
				overrideConflict = true
			}
			if overrideConflict {
				fixes = append(fixes, "remove or correct the named settings in compose.override.yaml, then restart the server")
			}
		case !errors.Is(err, fs.ErrNotExist):
			conflicts = append(conflicts, fmt.Sprintf("%s: cannot read the override: %v", overrideFile, err))
			fixes = append(fixes, "fix the readable compose.override.yaml, then restart the server")
		}
	}
	if len(conflicts) > 0 {
		c.Status, c.Summary = Error, "the Mistral Public Preview environment conflicts with config.toml"
		c.Detail, c.Fix = strings.Join(conflicts, "; "), strings.Join(fixes, "; ")
		return c
	}
	c.Status, c.Summary = OK, "Mistral Public Preview temperature and reasoning settings match config.toml"
	return c
}

// mistralOverrideValue reads one uncommented Compose environment setting in
// either map (KEY: value) or list (- KEY=value) form, with optional quotes.
func mistralOverrideValue(raw []byte, key string) (string, bool) {
	re := regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]*)?["']?` + regexp.QuoteMeta(key) + `["']?[ \t]*[:=][ \t]*["']?([^ \t\r\n#"']+)`)
	m := re.FindSubmatch(raw)
	if m == nil {
		return "", false
	}
	return string(m[1]), true
}
