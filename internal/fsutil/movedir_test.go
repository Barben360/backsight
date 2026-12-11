package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// MoveDir takes the place of nothing or of an empty folder, and of nothing
// else: whatever holds something, or points somewhere, is left as it is.
func TestMoveDirReplacesAnEmptyFolderOnly(t *testing.T) {
	link := func(to string) func(string) error {
		return func(p string) error { return os.Symlink(to, p) }
	}
	elsewhere := t.TempDir()
	for name, c := range map[string]struct {
		put   func(string) error
		moved bool
	}{
		"nothing":                {func(string) error { return nil }, true},
		"an empty folder":        {func(p string) error { return os.Mkdir(p, 0o700) }, true},
		"a file":                 {func(p string) error { return os.WriteFile(p, []byte("mine"), 0o600) }, false},
		"an empty file":          {func(p string) error { return os.WriteFile(p, nil, 0o600) }, false},
		"a link to a folder":     {link(elsewhere), false},
		"a link to nothing":      {link(filepath.Join(elsewhere, "gone")), false},
		"a folder with a folder": {func(p string) error { return os.MkdirAll(filepath.Join(p, "mine"), 0o700) }, false},
		"a folder with one hidden": {func(p string) error {
			_ = os.Mkdir(p, 0o700)
			return os.WriteFile(filepath.Join(p, ".mine"), nil, 0o600)
		}, false},
	} {
		dir := t.TempDir()
		from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
		if err := os.Mkdir(from, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(from, "new"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := c.put(to); err != nil {
			t.Logf("%s: %v", name, err) // links need a right on Windows
			continue
		}
		before, _ := os.Lstat(to)
		err := MoveDir(from, to)
		_, serr := os.Stat(filepath.Join(to, "new"))
		if moved := err == nil && serr == nil; moved != c.moved {
			t.Errorf("%s: moved %t, want %t (%v)", name, moved, c.moved, err)
		}
		if c.moved {
			continue
		}
		if after, err := os.Lstat(to); err != nil || !os.SameFile(before, after) {
			t.Errorf("%s: gone or replaced (%v)", name, err)
		}
		if _, err := os.Stat(filepath.Join(from, "new")); err != nil {
			t.Errorf("%s: from is gone: %v", name, err)
		}
	}
}

func TestMountPoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plain")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if MountPoint(dir) {
		t.Error("a plain folder is taken for a mount point")
	}
	if _, err := os.Stat("/proc/self"); runtime.GOOS != "linux" || err != nil {
		t.Skip("no mount point known here")
	}
	if !MountPoint("/proc") {
		t.Error("/proc is a mount point")
	}
}
