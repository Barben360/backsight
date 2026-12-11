package retain

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func (e *env) rootsOf(p string) []string {
	e.t.Helper()
	got, err := e.f.Attribution.RootsOf(p)
	if err != nil {
		e.t.Fatal(err)
	}
	return got
}

// spelled gives dirs as the file system spells them: git answers with long
// names, where a Windows TEMP may be in 8.3 form (RUNNER~1).
func spelled(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		// A removed directory has no spelling but its parents'.
		tail := ""
		for p := d; ; p = filepath.Dir(p) {
			if real, err := filepath.EvalSymlinks(p); err == nil {
				d = filepath.Join(real, tail)
				break
			}
			if p == filepath.Dir(p) {
				break
			}
			tail = filepath.Join(filepath.Base(p), tail)
		}
		out = append(out, d)
	}
	return out
}

// throwawayDir is a directory under os.TempDir, where t.TempDir is not
// when GOTMPDIR is set.
func throwawayDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(os.TempDir(), "roots")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// launched records session sid's main ledger as a flush leaves it.
func (e *env) launched(sid string, st mainLedger) {
	e.t.Helper()
	raw, _ := json.Marshal(st)
	path, _ := e.f.Attribution.mainPaths(sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// A project's directory stays known by its name once it is kept out of
// memory, even when none of its sessions was ever recorded: the flush of
// an excluded session leaves its directory, and no turn.
func TestRootsOfAProjectKeptOut(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	billing, secret, vault := e.ownRepo("billing", ""), e.ownRepo("secret", ""), e.ownRepo("vault", "")
	e.f.Exclude = []string{secret, vault}
	e.f.Attribution.Exclude = e.f.Exclude
	e.recordIn(secret, "s1", "u1", "user", 0, "private")
	e.recordIn(billing, "s2", "u2", "user", 0, "work")
	e.recordIn(vault, "s2", "u3", "user", 1, "private too")
	e.flush("s1", Options{Force: true})
	e.flush("s2", Options{Force: true})
	if n := len(e.ledger()); n != 0 {
		t.Fatalf("%d turns of an excluded session recorded", n)
	}
	for name, want := range map[string][]string{"secret": {secret}, "vault": {vault}, "billing": {billing}, "unknown": nil} {
		if got := e.rootsOf(name); !reflect.DeepEqual(spelled(got), spelled(want)) {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

// A checkout whose turns were filed under a name it no longer gives is not
// that name's: a namesake renamed by its .backsight.toml is told apart.
func TestRootsOfLeavesACheckoutNamedOtherwiseToday(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	alpha := e.ownRepo("alpha", "")
	// only the record of its turns knows alpha's checkout
	for _, x := range turns("s1", 1, clockAt(12, 0), "alpha") {
		x.Agent = x.Turn
		x.Votes.Roots = map[string]string{"alpha": alpha}
		if _, err := e.f.Attribution.keepAgent(x); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.rootsOf("alpha"); len(got) != 1 {
		t.Fatalf("before: %v", got)
	}
	if err := os.WriteFile(filepath.Join(alpha, ".backsight.toml"), []byte("project = \"alpha-client\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := e.rootsOf("alpha"); len(got) != 0 {
		t.Errorf("renamed: %v", got)
	}
}

// A launch directory is a project's root only when it names the project:
// its main checkout, never a subdirectory, a clone in a throwaway place, a
// directory named otherwise or a removed worktree.
func TestRootsOfLaunchDirectories(t *testing.T) {
	e := newEnv(t)
	e.attributed()
	home := e.f.Resolver.Home()
	tool := e.ownRepo("tool", "")
	sub := filepath.Join(tool, "cmd")
	plain := filepath.Join(home, "journal-2026")
	if err := os.MkdirAll(filepath.Join(plain, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plain, ".backsight.toml"), []byte("project = \"tool\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mk := func(p string) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gitInit := func(dir string, args ...string) string {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"init", "-q", mk(dir)}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v\n%s", err, out)
		}
		return dir
	}
	mk(filepath.Join(home, "data", "tool"))
	apart := gitInit(filepath.Join(home, "apart"), "--separate-git-dir", filepath.Join(home, "data", "tool", ".git"))
	link := filepath.Join(home, "link")
	linked := os.Symlink(tool, link) == nil // Windows may refuse one
	for name, c := range map[string]struct {
		st   mainLedger
		want []string
	}{
		"a removed worktree, its folder left": {mainLedger{Launch: filepath.Join(mk(filepath.Join(home, "trees", "tool")), "fix-1"), Project: "tool"}, nil},
		"a repository below such a folder":    {mainLedger{Launch: gitInit(filepath.Join(home, "box", "tool", "other")), Project: "other"}, nil},
		"removed, filed under another":        {mainLedger{Launch: filepath.Join(home, "old", "tool", "cmd"), Project: "billing"}, nil},
		"removed from the checkout":           {mainLedger{Launch: filepath.Join(tool, "gone"), Project: "tool"}, []string{tool}},
		"its git directory elsewhere":         {mainLedger{Launch: apart, Project: "tool"}, []string{apart}},
		"through a link":                      {mainLedger{Launch: link, Project: "billing"}, []string{tool}},
		"a subdirectory":                      {mainLedger{Launch: mk(sub), Project: "tool"}, []string{tool}},
		"filed elsewhere since":               {mainLedger{Launch: mk(sub), Project: "billing"}, []string{tool}},
		"named by its file":                   {mainLedger{Launch: plain, Project: "tool"}, []string{plain}},
		"under such a directory":              {mainLedger{Launch: filepath.Join(plain, "sub"), Project: "billing"}, []string{plain}},
		"removed, from inside":                {mainLedger{Launch: filepath.Join(home, "old", "tool", "cmd"), Project: "tool"}, []string{filepath.Join(home, "old", "tool")}},
		"a removed checkout":                  {mainLedger{Launch: filepath.Join(home, "old", "tool"), Project: "tool"}, []string{filepath.Join(home, "old", "tool")}},
		"a removed worktree":                  {mainLedger{Launch: filepath.Join(home, "wt", "fix-1"), Project: "tool"}, nil},
		"launched elsewhere":                  {mainLedger{Launch: mk(filepath.Join(home, "notes")), Project: "tool"}, nil},
		"a clone in the cache":                {mainLedger{Launch: mk(filepath.Join(home, ".cache", "tool")), Project: "tool"}, nil},
		"a clone in the tmp dir":              {mainLedger{Launch: mk(filepath.Join(throwawayDir(t), "tool")), Project: "tool"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if c.st.Launch == link && !linked {
				t.Skip("no symbolic link here")
			}
			_ = os.RemoveAll(e.f.Attribution.Dir)
			other := c.st
			other.Project = "elsewhere" // a session filed elsewhere first hides nothing
			e.launched("s0", other)
			e.launched("s1", c.st)
			if got := e.rootsOf("tool"); !reflect.DeepEqual(spelled(got), spelled(c.want)) {
				t.Errorf("%v, want %v", got, c.want)
			}
		})
	}
}
