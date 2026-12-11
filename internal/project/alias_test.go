package project

import (
	"path/filepath"
	"slices"
	"testing"
)

// A folded project's name is the project it was folded into, whatever
// gave it: git's main worktree, a linked worktree, a plain directory, an
// untracked .backsight.toml project key (the alias wins over it) and
// related; the transverse pool and other names are kept.
func TestAliasesNameTheFoldedIntoProject(t *testing.T) {
	home, r := fixture(t)
	write(t, filepath.Join(home, "notes", "sub", ".backsight.toml"), "project = \"billing\"\nrelated = [\"billing\", \"shop\", \"ledger\"]\n")
	r.WithAliases(map[string]string{"billing": "ledger", "notes": "ledger"})
	cases := map[string]string{
		filepath.Join(home, "work", "billing"):   "ledger",
		filepath.Join(home, "wt", "billing-fix"): "ledger",
		filepath.Join(home, "notes"):             "ledger",
		filepath.Join(home, "notes", "sub"):      "ledger",
		home:                                     ".claude",
		filepath.Join(home, "gone", "other"):     "other",
	}
	for cwd, want := range cases {
		if got, _ := r.Named(cwd); got != want {
			t.Errorf("%s: %q, want %q", cwd, got, want)
		}
	}
	if got := r.Related(filepath.Join(home, "notes", "sub")); !slices.Equal(got, []string{"ledger", "shop"}) {
		t.Errorf("related %v", got)
	}
	// the key named the project on purpose: still explicit under its alias
	if !r.Explicit(filepath.Join(home, "notes", "sub")) || r.Explicit(filepath.Join(home, "work", "billing")) {
		t.Error("explicit")
	}
	if r.Canonical("shop") != "shop" || (*Resolver)(nil).Canonical("billing") != "billing" {
		t.Error("canonical")
	}
}
