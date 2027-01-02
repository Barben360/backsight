package cli

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

func TestSetupPreviewHistoricalQueues(t *testing.T) {
	t.Run("Mistral 5 records the exact acknowledged scope", func(t *testing.T) {
		home, f := setupMachine(t)
		withLLMKey(t, home)
		oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
		notes := importFolder(t, home)
		code, out, errOut := run(t, "setup",
			"--answer", "provider=mistral",
			"--answer", "model=mistral-5-flash",
			"--answer", "ack_preview=yes",
			"--answer", "consent=yes",
			"--answer", "backfill=yes",
			"--answer", "import=yes",
			"--answer", "import_path="+notes,
			"--non-interactive", "--json")
		if code != output.OK {
			t.Fatalf("setup: exit %d\n%s\n%s", code, out, errOut)
		}
		cmds := f.commands()
		var backfill, imported string
		for _, cmd := range cmds {
			if strings.HasPrefix(cmd, "retain backfill ") {
				backfill = cmd
			}
			if strings.HasPrefix(cmd, "import ") {
				imported = cmd
			}
		}
		if !strings.HasSuffix(backfill, " --allow-preview") || strings.Count(backfill, "--allow-preview") != 1 {
			t.Errorf("historical backfill lacks one Preview allowance: %q", backfill)
		}
		if imported != "import "+notes+" --allow-preview" {
			t.Errorf("historical import lacks one Preview allowance: %q", imported)
		}
		d := pathsOf(home)
		cfg, err := config.Load(d.ConfigFile(), d, home)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := setup.Load(d.SetupFile())
		if err != nil {
			t.Fatal(err)
		}
		st, err := state.Load(d.StateFile())
		if err != nil {
			t.Fatal(err)
		}
		required, confirmed, current, _, err := previewScopeForState(cfg, rec, &st)
		recorded, ok := rec.PreviewConsents[st.ConsentHostID]
		if err != nil || !required || !confirmed || current == nil || current.Model != "mistral-5-flash" || !ok || !recorded.Acknowledged || !recorded.SameScope(*current) {
			t.Errorf("setup did not record the exact current scope: required %v confirmed %v current %+v recorded %+v, %v", required, confirmed, current, recorded, err)
		}
	})

	t.Run("Small 4 keeps its commands unchanged", func(t *testing.T) {
		home, f := setupMachine(t)
		withLLMKey(t, home)
		oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)
		code, out, errOut := run(t, "setup", "--answer", "provider=mistral", "--answer", "model=mistral-small-2603", "--answer", "consent=yes", "--answer", "backfill=yes", "--non-interactive", "--json")
		if code != output.OK {
			t.Fatalf("setup: exit %d\n%s\n%s", code, out, errOut)
		}
		for _, cmd := range f.commands() {
			if strings.HasPrefix(cmd, "retain backfill ") && strings.Contains(cmd, "--allow-preview") {
				t.Errorf("Small 4 gained a Preview flag: %q", cmd)
			}
		}
	})
}

// Codex's memories, accepted on a Preview model, are queued as the other
// historical sends are; the command of a failed step would work too.
func TestSetupPreviewImportsCodexMemories(t *testing.T) {
	for model, want := range map[string]bool{"mistral-5-flash": true, "mistral-small-2603": false} {
		for _, fails := range []bool{false, true} {
			_, _, steps, _ := codexWithMemories(t)
			if fails {
				steps.fail["import"] = &output.Error{Code: output.Blocked, Message: "the server is busy"}
			}
			code, out, errOut := run(t, "setup", "--answer", "provider=mistral", "--answer", "model="+model, "--answer", "ack_preview=yes", "--answer", "tools=codex",
				"--answer", "codex_import=yes", "--answer", "consent=yes", "--non-interactive", "--json")
			if code != output.OK {
				t.Fatalf("%s: exit %d\n%s%s", model, code, out, errOut)
			}
			i := stepCallIndex(steps, "import --from codex")
			if i < 0 || slices.Contains(steps.calls[i], "--allow-preview") != want {
				t.Errorf("%s: import call %d of %v, --allow-preview wanted %v", model, i, steps.commands(), want)
			}
			if fails {
				for _, st := range parseSetup(t, out).Data.Steps {
					if st.Name == "codex_import" && (st.Status != "skipped" || strings.Contains(st.Detail, "--allow-preview") != want) {
						t.Errorf("%s: %+v, the flag wanted %v", model, st, want)
					}
				}
			}
		}
	}
}
