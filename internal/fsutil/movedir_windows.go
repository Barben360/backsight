package fsutil

import (
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// MoveDir renames the folder from to to, which is missing or an empty
// folder: anything else there, a link included, is left as it is and makes
// an error. Windows replaces no folder, so an empty one is removed first,
// by a call that removes empty folders only, and the move then replaces
// nothing. Held files are waited for (RetryFor).
func MoveDir(from, to string) error {
	st, err := os.Lstat(to)
	switch {
	case err == nil && !st.IsDir(): // RemoveDirectory would take a link to a folder
		return fmt.Errorf("%s: %w", to, fs.ErrExist)
	case err == nil:
		name, err := windows.UTF16PtrFromString(to)
		if err != nil {
			return err
		}
		if err := retry(func() error { return windows.RemoveDirectory(name) }); err != nil {
			return &os.PathError{Op: "rmdir", Path: to, Err: err}
		}
	}
	return moveNoReplace(from, to)
}

// moveNoReplace renames from to to, failing when anything is at to by
// then: os.Rename passes MOVEFILE_REPLACE_EXISTING, under which a folder
// takes the place of a file saved there since the check. Held files are
// waited for (RetryFor).
func moveNoReplace(from, to string) error {
	f, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	if err := retry(func() error { return windows.MoveFileEx(f, t, 0) }); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

// RemoveAllRetry is os.RemoveAll, retrying for RetryFor while a file in path
// is held by another process (an indexer, an antivirus).
func RemoveAllRetry(path string) error {
	return retry(func() error { return os.RemoveAll(path) })
}

// MountPoint is false: a volume mounted in a folder is a reparse point,
// which os.Lstat does not take for a folder.
func MountPoint(string) bool { return false }
