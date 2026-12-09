//go:build windows

package testtool

import "syscall"

// alive reports whether the process runs: its handle is not signalled yet.
func alive(pid int) bool {
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	ev, err := syscall.WaitForSingleObject(h, 0)
	return err == nil && ev == syscall.WAIT_TIMEOUT
}

// waitGone returns once the process has exited, whatever the time it
// takes (go test's -timeout ends one that never does).
func waitGone(pid int) {
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	_, _ = syscall.WaitForSingleObject(h, syscall.INFINITE)
}
