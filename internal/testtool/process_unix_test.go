//go:build !windows

package testtool

import (
	"os"
	"syscall"
	"time"
)

// alive reports whether the process runs: signal 0 reaches it (Linux
// holds a pidfd, so a reused PID is not taken for it).
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// waitGone returns once the process has exited, whatever the time it
// takes (go test's -timeout ends one that never does). It is not the
// test's child: there is nothing to Wait on, only to look at.
func waitGone(pid int) {
	for alive(pid) {
		time.Sleep(10 * time.Millisecond)
	}
}
