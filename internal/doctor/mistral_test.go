package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

var testMistralTemperatureKeys = []string{
	"HINDSIGHT_API_LLM_TEMPERATURE",
	"HINDSIGHT_API_LLM_TEMPERATURE_VERIFICATION",
	"HINDSIGHT_API_LLM_TEMPERATURE_RETAIN",
	"HINDSIGHT_API_LLM_TEMPERATURE_REFLECT",
	"HINDSIGHT_API_LLM_TEMPERATURE_CONSOLIDATION",
	"HINDSIGHT_API_LLM_TEMPERATURE_MENTAL_MODEL_REFRESH",
}

func testMistralEnv(effort string) string {
	var b strings.Builder
	for _, key := range testMistralTemperatureKeys {
		fmt.Fprintf(&b, "%s=none\n", key)
	}
	if effort != "" {
		fmt.Fprintf(&b, "HINDSIGHT_API_LLM_REASONING_EFFORT=%s\n", effort)
	}
	return b.String()
}

func putMistralConfig(t *testing.T, f *fixture, runtime, model, effort string) string {
	t.Helper()
	composeDir := filepath.Join(f.env.Dirs.Data, "server")
	var b strings.Builder
	fmt.Fprintf(&b, "[server]\nurl = \"http://127.0.0.1:1\"\ncompose_dir = %s\n", testtool.TOMLStr(composeDir))
	if runtime == "remote" {
		b.WriteString("mode = \"remote\"\n")
	} else if runtime != "" {
		fmt.Fprintf(&b, "runtime = %s\n", testtool.TOMLStr(runtime))
	}
	fmt.Fprintf(&b, "\n[llm]\nprovider = \"openai\"\nmodel = %s\nbase_url = \"https://api.mistral.ai/v1\"\n", testtool.TOMLStr(model))
	if effort != "" {
		fmt.Fprintf(&b, "reasoning_effort = %s\n", testtool.TOMLStr(effort))
	}
	put(t, f.env.Dirs.ConfigFile(), b.String(), 0o600)
	return composeDir
}

func mistralCheckOrNil(r Report) *Check {
	for i := range r.Checks {
		if r.Checks[i].ID == "mistral" {
			return &r.Checks[i]
		}
	}
	return nil
}

func TestMistralDoctorAcceptsRenderedDockerAndNativeEnvironments(t *testing.T) {
	for _, tc := range []struct {
		name, runtime, effort string
	}{
		{name: "docker", effort: ""},
		{name: "native with explicit reasoning", runtime: "native", effort: "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			composeDir := putMistralConfig(t, f, tc.runtime, "mistral-5-flash", tc.effort)
			envFile := filepath.Join(composeDir, ".env")
			if tc.runtime == "native" {
				testtool.SkipMacOS(t, "the native runtime is refused there (config.NativeRefusal)")
				envFile = filepath.Join(composeDir, "native", "server.env")
			}
			put(t, envFile, testMistralEnv(tc.effort), 0o600)
			if tc.runtime == "" {
				put(t, filepath.Join(composeDir, "compose.override.yaml"), "services:\n  hindsight:\n    environment:\n      - HINDSIGHT_API_LLM_TEMPERATURE=none\n", 0o600)
			}
			c := mistralCheckOrNil(f.run())
			if c == nil || c.Status != OK {
				t.Fatalf("check %+v, want OK", c)
			}
		})
	}
}

func TestMistralDoctorNamesGeneratedEnvironmentConflicts(t *testing.T) {
	for _, runtime := range []string{"", "native"} {
		t.Run(runtime, func(t *testing.T) {
			f := newFixture(t)
			composeDir := putMistralConfig(t, f, runtime, "mistral-5-flash", "")
			envFile := filepath.Join(composeDir, ".env")
			if runtime == "native" {
				testtool.SkipMacOS(t, "the native runtime is refused there (config.NativeRefusal)")
				envFile = filepath.Join(composeDir, "native", "server.env")
			}
			raw := strings.Replace(testMistralEnv(""), "HINDSIGHT_API_LLM_TEMPERATURE_RETAIN=none", "HINDSIGHT_API_LLM_TEMPERATURE_RETAIN=0.1", 1) +
				"HINDSIGHT_API_LLM_REASONING_EFFORT=low\n"
			put(t, envFile, raw, 0o600)
			c := mistralCheckOrNil(f.run())
			if c == nil || c.Status != Error {
				t.Fatalf("check %+v, want Error", c)
			}
			for _, want := range []string{"HINDSIGHT_API_LLM_TEMPERATURE_RETAIN", "HINDSIGHT_API_LLM_REASONING_EFFORT"} {
				if !strings.Contains(c.Detail, want) {
					t.Errorf("detail %q lacks %s", c.Detail, want)
				}
			}
			if !strings.Contains(c.Fix, "backsight server render") {
				t.Errorf("fix %q", c.Fix)
			}
			after, err := os.ReadFile(envFile)
			if err != nil || string(after) != raw {
				t.Errorf("doctor edited the environment: %v", err)
			}
		})
	}
}

func TestMistralDoctorNamesComposeOverrideConflicts(t *testing.T) {
	f := newFixture(t)
	composeDir := putMistralConfig(t, f, "", "mistral-5-flash", "")
	put(t, filepath.Join(composeDir, ".env"), testMistralEnv(""), 0o600)
	override := "services:\n  hindsight:\n    environment:\n      - HINDSIGHT_API_LLM_TEMPERATURE=0.0\n      HINDSIGHT_API_LLM_REASONING_EFFORT: low\n"
	overrideFile := filepath.Join(composeDir, "compose.override.yaml")
	put(t, overrideFile, override, 0o600)
	c := mistralCheckOrNil(f.run())
	if c == nil || c.Status != Error {
		t.Fatalf("check %+v, want Error", c)
	}
	for _, want := range []string{"HINDSIGHT_API_LLM_TEMPERATURE", "HINDSIGHT_API_LLM_REASONING_EFFORT", "compose.override.yaml"} {
		if !strings.Contains(c.Detail+c.Fix, want) {
			t.Errorf("detail/fix %q %q lacks %s", c.Detail, c.Fix, want)
		}
	}
	after, err := os.ReadFile(overrideFile)
	if err != nil || string(after) != override {
		t.Errorf("doctor edited the override: %v", err)
	}
}

func TestMistralDoctorReportsAMissingEnvironment(t *testing.T) {
	f := newFixture(t)
	putMistralConfig(t, f, "", "mistral-5-flash", "")
	c := mistralCheckOrNil(f.run())
	if c == nil || c.Status != Info || !strings.Contains(c.Fix, "backsight server render") {
		t.Fatalf("check %+v, want Info with the render fix", c)
	}
}

func TestMistralDoctorSkipsOrdinaryAndRemoteConfigurations(t *testing.T) {
	for _, tc := range []struct {
		name, runtime, model string
	}{
		{name: "Small 4", model: "mistral-small-2603"},
		{name: "remote", runtime: "remote", model: "mistral-5-flash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			composeDir := putMistralConfig(t, f, tc.runtime, tc.model, "")
			put(t, filepath.Join(composeDir, ".env"), "HINDSIGHT_API_LLM_TEMPERATURE=0.0\n", 0o600)
			if c := mistralCheckOrNil(f.run()); c != nil {
				t.Fatalf("unexpected local check %+v", c)
			}
		})
	}
}
