package retain

import (
	"os"
	"testing"
	"time"
)

// TestMain writes every retain time in UTC unless a test picks a zone
// (inZone): the tests' expected lines hold whatever the host's zone.
func TestMain(m *testing.M) {
	localZone = func() *time.Location { return time.UTC }
	os.Exit(m.Run())
}
