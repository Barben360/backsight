//go:build !windows

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// MoveDir renames the folder from to to, which is missing or an empty
// folder: anything else there, a link included, is left as it is and makes
// an error. In one call of the system, so nothing is removed first and what
// appears at to meanwhile is safe. (os.Rename refuses any folder at to.)
func MoveDir(from, to string) error {
	for {
		err := syscall.Rename(from, to)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EINTR) {
			return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
		}
	}
}

// RemoveAllRetry is os.RemoveAll on Unix.
func RemoveAllRetry(path string) error { return os.RemoveAll(path) }

// MountPoint tells whether a file system is mounted on the folder path,
// which then cannot be renamed nor replaced. A folder mounted on its own
// disk (a bind mount) is not seen.
func MountPoint(path string) bool {
	var at, above syscall.Stat_t
	if syscall.Stat(path, &at) != nil || syscall.Stat(filepath.Dir(path), &above) != nil {
		return false
	}
	return at.Dev != above.Dev
}
