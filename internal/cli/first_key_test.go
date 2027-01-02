package cli

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
)

// A first install, whatever the provider and whichever comes first, the key
// or setup's answers: the key is typed once.
func TestFirstInstallAsksForTheKeyOnce(t *testing.T) {
	for _, provider := range []string{"deepseek", "openai", "mistral"} {
		for _, keyFirst := range []bool{true, false} {
			t.Run(provider+" key first "+strconv.FormatBool(keyFirst), func(t *testing.T) {
				home, f := setupMachine(t)
				t.Setenv("LLM", "fakellmkey")
				set := func() {
					t.Helper()
					if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
						t.Fatal(errOut)
					}
				}
				args := []string{"setup", "--answer", "provider=" + provider, "--answer", "consent=yes", "--non-interactive", "--json"}
				if provider == "mistral" {
					args = append(args, "--answer", "model=mistral-small-2603")
				}
				if keyFirst {
					set()
				} else {
					if code, out, errOut := run(t, args...); code != output.NeedsUser || !strings.Contains(out+errOut, "llm_api_key") {
						t.Fatalf("no key: exit %d\n%s%s", code, out, errOut)
					}
					set()
					args = []string{"setup", "--resume", "--non-interactive", "--json"}
				}
				if code, out, errOut := run(t, args...); code != output.OK || len(f.calls) == 0 {
					t.Fatalf("the key was asked for again: exit %d\n%s%s", code, out, errOut)
				}
				// Once the install has passed, the key belongs to its provider.
				rec, err := setup.Load(pathsOf(home).SetupFile())
				if err != nil || rec == nil || rec.LLMKey == nil || !rec.LLMKey.Confirmed {
					t.Errorf("the key's scope was not recorded: %+v, %v", rec, err)
				}
			})
		}
	}
}

// A key typed for the provider of a stopped first setup is not taken for
// another provider's.
func TestKeyOfAStoppedFirstSetupIsNotAnotherProviders(t *testing.T) {
	home, f := setupMachine(t)
	t.Setenv("LLM", "fakellmkey")
	setupOf := func(provider string) (int, string) {
		code, out, errOut := run(t, "setup", "--answer", "provider="+provider, "--answer", "consent=yes", "--non-interactive", "--json")
		return code, out + errOut
	}
	if code, out := setupOf("deepseek"); code != output.NeedsUser {
		t.Fatalf("no key: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(pathsOf(home).ConfigFile()); err == nil {
		t.Fatal("setup wrote config.toml before the key: this test no longer covers a first setup")
	}
	if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
		t.Fatal(errOut)
	}
	f.calls = nil
	if code, out := setupOf("openai"); code != output.NeedsUser || !strings.Contains(out, "secret set llm_api_key") || len(f.calls) != 0 {
		t.Errorf("a DeepSeek key went to OpenAI: exit %d, calls %v\n%s", code, f.commands(), out)
	}
}

// Setup, install and secret set name the key's provider from the same
// config: a rerun asks for nothing again, whichever way the endpoint was given.
func TestSetupRerunKeepsTheKeyOfAnEndpoint(t *testing.T) {
	for name, answers := range map[string][]string{
		"Mistral's endpoint through openai": {"provider=openai", "base_url=https://api.mistral.ai/v1", "model=mistral-small-2603"},
		"a compatible endpoint":             {"provider=openai", "base_url=https://llm.example.test/v1", "model=house-model"},
	} {
		for _, keyFirst := range []bool{true, false} {
			t.Run(name+" key first "+strconv.FormatBool(keyFirst), func(t *testing.T) {
				home, _ := setupMachine(t)
				t.Setenv("LLM", "fakellmkey")
				set := func() {
					t.Helper()
					if code, _, errOut := run(t, "secret", "set", "llm_api_key", "--from-env", "LLM"); code != output.OK {
						t.Fatal(errOut)
					}
				}
				args := []string{"setup", "--answer", "consent=yes", "--non-interactive", "--json"}
				first := args
				for _, a := range answers {
					first = append(first, "--answer", a)
				}
				if keyFirst {
					set()
				} else {
					if code, out, errOut := run(t, first...); code != output.NeedsUser {
						t.Fatalf("no key: exit %d\n%s%s", code, out, errOut)
					}
					set()
				}
				if code, out, errOut := run(t, first...); code != output.OK {
					t.Fatalf("first setup: exit %d\n%s%s", code, out, errOut)
				}
				replaceConfigText(t, home, "[llm]", "# mine now\n[llm]")
				if code, out, errOut := run(t, args...); code != output.OK {
					t.Errorf("rerun: exit %d\n%s%s", code, out, errOut)
				}
			})
		}
	}
}
