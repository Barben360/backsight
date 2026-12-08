package fileimport

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/retain"
)

// A date-only front matter reaches the server as the day it names, in
// this machine's zone, whatever that zone: parsed as the local midnight,
// sent with the local offset.
func TestADateOnlyFrontMatterIsSentAsItsDay(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for _, day := range []string{"2026-01-15", "2026-07-01"} { // winter and summer offsets
		at, ok := FrontmatterDate([]byte("---\ndate: "+day+"\n---\nbody"), now)
		if !ok {
			t.Fatalf("%s not parsed", day)
		}
		item, _ := retain.ImportItem("claude-memory", retain.ImportFile{DocumentID: "import:x", Project: "billing", Date: at})
		raw, _ := json.Marshal(item)
		var wire struct {
			Timestamp string `json:"timestamp"`
		}
		_ = json.Unmarshal(raw, &wire)
		if len(wire.Timestamp) < 19 || wire.Timestamp[:19] != day+"T00:00:00" {
			t.Errorf("date: %s sent as %s", day, wire.Timestamp)
		}
	}
}
