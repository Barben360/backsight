//go:build windows

package supervise

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procQueryInfoJob = kernel32.NewProc("QueryInformationJobObject")

// jobLimitFlags reads a job's extended limit flags, through LazyProc.Call
// so the out-struct stays off the goroutine stack.
func jobLimitFlags(t *testing.T, job windows.Handle) uint32 {
	t.Helper()
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	if r, _, e := procQueryInfoJob.Call(uintptr(job), uintptr(windows.JobObjectExtendedLimitInformation), uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info), 0); r == 0 {
		t.Fatalf("QueryInformationJobObject: %v", e)
	}
	return info.BasicLimitInformation.LimitFlags
}

func TestKillOnCloseJobSetsTheLimit(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	if f := jobLimitFlags(t, job); f&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Fatalf("limit flags %#x lack KILL_ON_JOB_CLOSE", f)
	}
}

func TestSetKillOnCloseRefusesABadHandle(t *testing.T) {
	if err := setKillOnClose(windows.InvalidHandle); err == nil {
		t.Fatal("setKillOnClose on an invalid handle returned no error")
	}
}
