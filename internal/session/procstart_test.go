//go:build linux || darwin

package session

import (
	"os"
	"testing"
	"time"
)

// initAt is when this test binary's package variables were set: after
// its process started.
var initAt = time.Now()

// startEarly is the most ProcessStart reads a start early: on Linux the
// boot time loses up to a second and the start up to a tick (10 ms), both
// cut, not rounded; ps loses up to a second.
const startEarly = time.Second + 10*time.Millisecond

// This process started after its binary was written and before its
// package variables were set: no bound on how long ago that was. The start
// is read early by up to startEarly, never late.
func TestProcessStartOfThisTest(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	built, err := os.Stat(exe)
	if err != nil {
		t.Fatal(err)
	}
	start, ok := ProcessStart(os.Getpid())
	if !ok || start.Before(built.ModTime().Add(-startEarly)) || start.After(initAt) {
		t.Errorf("this test process started at %v (%v), want between its binary's write %v and its start-up %v", start, ok, built.ModTime(), initAt)
	}
	if _, ok := ProcessStart(1 << 30); ok {
		t.Error("a pid that cannot exist has a start time")
	}
}
