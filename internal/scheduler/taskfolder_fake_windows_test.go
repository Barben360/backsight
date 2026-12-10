//go:build windows && amd64

package scheduler

import (
	"errors"
	"strings"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fakeCOM stands in for ITaskService or ITaskFolder: its first word is
// its vtable, as a COM object's, whose slots are Go callbacks
// (syscall.NewCallback), so the code under test calls it through the
// same SyscallN path as the real one.
type fakeCOM struct {
	vtbl *[32]uintptr

	connectHR   uintptr    // what Connect returns
	getFolderHR uintptr    // what GetFolder returns
	folder      *comObject // what GetFolder writes through its out-pointer
	moveStack   bool       // GetFolder grows the goroutine's stack before writing
	deleteHR    uintptr    // what DeleteFolder returns
	deleted     []string   // the names DeleteFolder was given
	releases    int
}

func (f *fakeCOM) object() *comObject { return (*comObject)(unsafe.Pointer(f)) }

// self is the fake a callback's this pointer names.
func self(this uintptr) *fakeCOM { return *(**fakeCOM)(unsafe.Pointer(&this)) }

var fakeVtables = sync.OnceValues(func() (svc, folder *[32]uintptr) {
	release := syscall.NewCallback(func(this uintptr) uintptr {
		self(this).releases++
		return 0
	})
	svc, folder = new([32]uintptr), new([32]uintptr)
	svc[vtRelease], folder[vtRelease] = release, release
	svc[vtConnect] = syscall.NewCallback(func(this, server, user, domain, password uintptr) uintptr {
		return self(this).connectHR
	})
	svc[vtGetFolder] = syscall.NewCallback(func(this, path, out uintptr) uintptr {
		f := self(this)
		if f.moveStack {
			stackSink = growStack(512) // 512 KiB: the goroutine's stack is copied elsewhere
		}
		slot := *(***comObject)(unsafe.Pointer(&out)) // out is the caller's ITaskFolder**
		*slot = f.folder
		return f.getFolderHR
	})
	folder[vtDeleteFolder] = syscall.NewCallback(func(this, name, flags uintptr) uintptr {
		f := self(this)
		f.deleted = append(f.deleted, windows.UTF16PtrToString(*(**uint16)(unsafe.Pointer(&name))))
		return f.deleteHR
	})
	return svc, folder
})

var stackSink byte

// growStack takes about n KiB of stack.
//
//go:noinline
func growStack(n int) byte {
	var buf [1024]byte
	buf[n%len(buf)] = byte(n)
	if n == 0 {
		return buf[0]
	}
	return growStack(n-1) + buf[(n+1)%len(buf)]
}

func fakes() (svc, folder *fakeCOM) {
	sv, fv := fakeVtables()
	folder = &fakeCOM{vtbl: fv}
	return &fakeCOM{vtbl: sv, folder: folder.object()}, folder
}

// deleteIn runs deleteFolder on its own goroutine, whose stack starts
// small (so a fake that grows it moves it), and turns a panic into a
// test failure.
func deleteIn(t *testing.T, svc *fakeCOM, name string) (deleted bool, err error) {
	t.Helper()
	done := make(chan any)
	go func() {
		defer func() { done <- recover() }()
		deleted, err = deleteFolder(svc.object(), name)
	}()
	if p := <-done; p != nil {
		t.Fatalf("deleteFolder panicked: %v", p)
	}
	return deleted, err
}

// GetFolder("\") succeeding with no folder (S_OK or S_FALSE, nothing
// written) is an error naming the call, never a nil object called.
func TestDeleteFolderNoFolderObject(t *testing.T) {
	for _, hr := range []uintptr{0, sFalse} {
		svc, folder := fakes()
		svc.folder, svc.getFolderHR = nil, hr
		deleted, err := deleteIn(t, svc, "bs-x")
		if deleted || err == nil || !strings.Contains(err.Error(), `ITaskService.GetFolder("\")`) || !strings.Contains(err.Error(), "no object") {
			t.Errorf("GetFolder HRESULT %#x with no object: deleted %v, %v", hr, deleted, err)
		}
		if len(folder.deleted) != 0 {
			t.Errorf("DeleteFolder was called: %q", folder.deleted)
		}
	}
}

// The folder GetFolder writes reaches the caller even when the
// goroutine's stack moves during the call (Go copies a stack to grow it,
// and a uintptr into the old one is not updated): the out-pointer must
// not live on the stack.
func TestDeleteFolderOutPointerSurvivesAStackMove(t *testing.T) {
	svc, folder := fakes()
	svc.moveStack = true
	deleted, err := deleteIn(t, svc, "bs-moved")
	if err != nil || !deleted {
		t.Fatalf("deleted %v, %v", deleted, err)
	}
	if len(folder.deleted) != 1 || folder.deleted[0] != "bs-moved" {
		t.Errorf("DeleteFolder got %q, want [bs-moved]", folder.deleted)
	}
	if folder.releases != 1 {
		t.Errorf("the folder was released %d times, want 1", folder.releases)
	}
}

// Each HRESULT of the calls maps to its outcome; the folder is released.
func TestDeleteFolderHRESULTs(t *testing.T) {
	const eFail = 0x80004005
	for _, c := range []struct {
		name                       string
		connect, getFolder, delete uintptr
		deleted                    bool
		errHas                     string
	}{
		{"deleted", 0, 0, 0, true, ""},
		{"not there", 0, 0, hrFileNotFound, false, ""},
		{"path not there", 0, 0, hrPathNotFound, false, ""},
		{"not empty", 0, 0, 0x80070091, false, "ITaskFolder.DeleteFolder"},
		{"connect refused", eFail, 0, 0, false, "ITaskService.Connect: HRESULT 0x80004005"},
		{"no root", 0, eFail, 0, false, `ITaskService.GetFolder("\"): HRESULT 0x80004005`},
		// Only the low 32 bits of RAX are the HRESULT.
		{"high bits", 0, 0, 0xFFFFFFFF00000000 | hrFileNotFound, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc, folder := fakes()
			svc.connectHR, svc.getFolderHR, folder.deleteHR = c.connect, c.getFolder, c.delete
			if c.getFolder != 0 {
				svc.folder = nil
			}
			deleted, err := deleteIn(t, svc, "bs-x")
			if deleted != c.deleted || (err == nil) != (c.errHas == "") || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
				t.Errorf("deleted %v, %v; want %v, an error with %q", deleted, err, c.deleted, c.errHas)
			}
			// A folder still holding a task is ERROR_DIR_NOT_EMPTY, which
			// the uninstall's caller tells apart through errors.Is.
			if c.delete == 0x80070091 && !errors.Is(err, syscall.Errno(0x91)) {
				t.Errorf("%v does not wrap ERROR_DIR_NOT_EMPTY", err)
			}
			reached := c.connect == 0 && c.getFolder == 0
			if reached && (len(folder.deleted) != 1 || folder.releases != 1) {
				t.Errorf("DeleteFolder got %q, the folder released %d times; want one each", folder.deleted, folder.releases)
			}
			if !reached && len(folder.deleted) != 0 {
				t.Errorf("DeleteFolder was called after a failure: %q", folder.deleted)
			}
		})
	}
}

// A call that returns an interface pointer (CoCreateInstance, GetFolder):
// a failure or no object is an error naming the call, an object is the
// object.
func TestObject(t *testing.T) {
	const what = "CoCreateInstance(TaskScheduler)"
	var none *comObject
	for _, hr := range []uintptr{0, sFalse, 0xFFFFFFFF00000000} {
		if o, err := object("bs-x", what, hr, &none); o != nil || err == nil || !strings.Contains(err.Error(), what+" returned no object") {
			t.Errorf("HRESULT %#x, no object: %v, %v", hr, o, err)
		}
	}
	svc, _ := fakes()
	some := svc.object()
	if o, err := object("bs-x", what, 0x80040154, &some); o != nil || err == nil || !strings.Contains(err.Error(), what+": HRESULT 0x80040154") {
		t.Errorf("a failed call: %v, %v", o, err)
	}
	if o, err := object("bs-x", what, 0, &some); o != some || err != nil {
		t.Errorf("an object: %v, %v", o, err)
	}
}

// Releasing no object does nothing.
func TestReleaseNil(t *testing.T) {
	defer func() {
		if p := recover(); p != nil {
			t.Errorf("release on nil panicked: %v", p)
		}
	}()
	var o *comObject
	o.release()
}
