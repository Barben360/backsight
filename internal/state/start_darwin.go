//go:build darwin

package state

import (
	"time"

	"golang.org/x/sys/unix"
)

// On macOS a lock's owner is told by its process's start time, as the
// kernel keeps it (sysctl kern.proc.pid: readable for any user's process).
// StartTicks holds it in microseconds since 1970, compared exactly: it is
// set once, when the process starts, and names one process across boots,
// so no boot id goes with it.

// startTicks is process pid's start time in microseconds since 1970; ok is
// false when it cannot be told (the process is gone).
func startTicks(pid int) (int64, bool) {
	if pid <= 0 {
		return 0, false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid {
		return 0, false
	}
	at := k.Proc.P_starttime
	us := at.Sec*1_000_000 + int64(at.Usec)
	return us, us > 0
}

// processStart is when process pid started; ok is false when it cannot be
// told. Only for a lock written without StartTicks (an older build): the
// wall clock may have moved since.
func processStart(pid int) (time.Time, bool) {
	us, ok := startTicks(pid)
	if !ok {
		return time.Time{}, false
	}
	return time.UnixMicro(us), true
}

// bootID is empty: a start time needs no boot to be read against.
func bootID() string { return "" }
