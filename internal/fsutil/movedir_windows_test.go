package fsutil

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// What appears at the target between MoveDir's check and its move is not
// replaced: the move itself refuses anything there.
func TestMoveNoReplaceLeavesWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "export.partial"), filepath.Join(dir, "export")
	if err := os.Mkdir(from, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := moveNoReplace(from, to); !errors.Is(err, fs.ErrExist) {
		t.Errorf("moved over a file: %v", err)
	}
	if raw, err := os.ReadFile(to); err != nil || string(raw) != "mine" {
		t.Errorf("the file there: %q %v", raw, err)
	}
	if err := os.Remove(to); err != nil {
		t.Fatal(err)
	}
	if err := moveNoReplace(from, to); err != nil {
		t.Errorf("onto nothing: %v", err)
	}
}
