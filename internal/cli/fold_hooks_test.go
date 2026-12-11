package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/output"
)

// search reads a folded name, asked for or given by BACKSIGHT_PROJECT, as
// the project it was folded into.
func TestSearchReadsAFoldedProjectAsTheOneItWasFoldedInto(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, "[projects]\naliases = { \"garage\" = \"atlas\", \"infra-tools\" = \"ledger\" }")
	recallAnswer = "[]"
	t.Chdir(filepath.Join(home, "billing"))
	scoped := func(args ...string) string {
		t.Helper()
		recallTags = nil
		if code, out, errOut := run(t, append([]string{"search"}, args...)...); code != output.OK {
			t.Fatalf("search %v: exit %d\n%s%s", args, code, out, errOut)
		}
		return strings.Join(recallTags, "|")
	}
	if j := scoped("--project", "garage", "postgres"); !strings.Contains(j, "project:atlas") || strings.Contains(j, "garage") {
		t.Errorf("--project garage: %q", j)
	}
	t.Setenv("BACKSIGHT_PROJECT", "infra-tools")
	if j := scoped("postgres"); !strings.Contains(j, "project:ledger,") || strings.Contains(j, "infra-tools") {
		t.Errorf("BACKSIGHT_PROJECT infra-tools: %q", j)
	}
}

// memory_search in a session recorded before a fold searches the project
// it was folded into.
func TestMCPSearchReadsTheSessionsFoldedProject(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	appendConfig(t, home, "[projects]\naliases = { \"billing\" = \"ledger\" }")
	cs := mcpConnect(t, home) // its session's project: billing
	recallAnswer = "[]"
	recallTags = nil
	if _, isErr := call(t, cs, "memory_search", map[string]any{"queries": []string{"postgres"}}); isErr {
		t.Fatal("search failed")
	}
	if j := strings.Join(recallTags, "|"); !strings.Contains(j, "project:ledger,") || strings.Contains(j, "project:billing") {
		t.Errorf("searched %q", j)
	}
}
