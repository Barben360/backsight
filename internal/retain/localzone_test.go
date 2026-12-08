package retain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the zones below whatever the host has

	"github.com/Barben360/backsight/internal/transcript"
)

// inZone makes retain write its times in zone name for the rest of the
// test (localZone), whatever the host's zone.
func inZone(t *testing.T, name string) {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	was := localZone
	localZone = func() *time.Location { return loc }
	t.Cleanup(func() { localZone = was })
}

// sentTimes are the timestamps an item carries as the server receives
// them: the item's own, then each turn line's.
func sentTimes(t *testing.T, seg Segment) (item string, turns []string) {
	t.Helper()
	raw, err := json.Marshal(seg.Item)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	for _, l := range lines(seg.Item.Content) {
		if l["role"] != "system" {
			turns = append(turns, l["timestamp"].(string))
		}
	}
	return wire.Timestamp, turns
}

func turnsAt(at ...time.Time) []transcript.Record {
	var rs []transcript.Record
	for i, a := range at {
		u := "u" + string(rune('1'+i))
		rs = append(rs, transcript.Record{UUID: u, SessionID: "s1", CWD: "/w/billing", Timestamp: a,
			Turns: []transcript.Turn{{Role: "user", Content: "turn " + u, Timestamp: a}}})
	}
	return rs
}

// A session whose turns fall on both sides of UTC midnight within one
// local day is sent with that one day, east and west of UTC: each time
// carries the machine's offset (decision 0096 §10).
func TestASessionAcrossUTCMidnightIsSentInOneLocalDay(t *testing.T) {
	before := time.Date(2026, 11, 11, 23, 44, 0, 0, time.UTC)
	after := time.Date(2026, 11, 12, 0, 30, 0, 0, time.UTC)
	for _, c := range []struct {
		zone, day string
		want      []string
	}{
		{"Europe/Paris", "2026-11-12", []string{"2026-11-12T00:44:00+01:00", "2026-11-12T01:30:00+01:00"}},
		{"America/New_York", "2026-11-11", []string{"2026-11-11T18:44:00-05:00", "2026-11-11T19:30:00-05:00"}},
	} {
		t.Run(c.zone, func(t *testing.T) {
			inZone(t, c.zone)
			item, turns := sentTimes(t, BuildSegment("claude-memory", "s1", "conversation:s1", turnsAt(before, after), 1, "billing", "m1", "test"))
			if strings.Join(turns, " ") != strings.Join(c.want, " ") {
				t.Errorf("turn lines %v, want %v", turns, c.want)
			}
			if item != c.want[0] {
				t.Errorf("item timestamp %s, want %s", item, c.want[0])
			}
			for _, ts := range append(turns, item) {
				if ts[:10] != c.day {
					t.Errorf("%s is not on %s", ts, c.day)
				}
			}
		})
	}
}

// The offset is the one of each record's instant, never the send's:
// daylight saving follows the record.
func TestTheOffsetFollowsDaylightSavingPerRecord(t *testing.T) {
	inZone(t, "Europe/Paris")
	// Paris moves to summer time on 2026-03-29 at 01:00 UTC.
	winter := time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)
	summer := time.Date(2026, 3, 29, 1, 30, 0, 0, time.UTC)
	item, turns := sentTimes(t, BuildSegment("claude-memory", "s1", "conversation:s1", turnsAt(winter, summer), 2, "billing", "m1", "test"))
	if want := "2026-03-29T01:30:00+01:00 2026-03-29T03:30:00+02:00"; strings.Join(turns, " ") != want {
		t.Errorf("turn lines %v, want %s", turns, want)
	}
	if item != "2026-03-29T01:30:00+01:00" {
		t.Errorf("item timestamp %s", item)
	}
}

// Notes, subagent reports and imported files carry the offset too; a
// note's document id is the one it had (its time in UTC), so a note
// queued before the update keeps its identity.
func TestNotesAndImportsCarryTheLocalOffset(t *testing.T) {
	inZone(t, "America/New_York")
	at := time.Date(2026, 7, 2, 1, 15, 0, 0, time.UTC) // 2026-07-01 21:15 in New York (EDT)
	stamp := func(it any) string {
		raw, _ := json.Marshal(it)
		var wire struct {
			Timestamp string `json:"timestamp"`
		}
		_ = json.Unmarshal(raw, &wire)
		return wire.Timestamp
	}
	const want = "2026-07-01T21:15:00-04:00"
	note := NewNote("claude-memory", "decision", "billing", "Use one bank.", at)
	if got := stamp(note.Item("m1")); got != want {
		t.Errorf("note: %s, want %s", got, want)
	}
	if note.DocumentID != "note:"+uuid5(nsBacksight, "claude-memory\nbilling\n2026-07-02T01:15:00Z\nUse one bank.") {
		t.Errorf("note document id changed: %s", note.DocumentID)
	}
	if got := stamp(NewSubagentNote("claude-memory", "s1", "a1", "Explore", "billing", "Found it.", at).Item("m1")); got != want {
		t.Errorf("subagent report: %s, want %s", got, want)
	}
	item, _ := ImportItem("claude-memory", ImportFile{DocumentID: "import:x", Project: "billing", Date: at})
	if got := stamp(item); got != want {
		t.Errorf("import: %s, want %s", got, want)
	}
	// An import with no date stays without one, never a pre-1900 offset.
	item, _ = ImportItem("claude-memory", ImportFile{DocumentID: "import:y", Project: "billing"})
	if got := stamp(item); got != "0001-01-01T00:00:00Z" {
		t.Errorf("undated import: %s", got)
	}
}

// A session straddling the update, on one PC: its segment 1 went out in
// UTC (the build before); after the update the document keeps its bytes,
// the ticks find nothing missing, and the session's next turn goes out
// with the offset, in a part of its own.
func TestASessionStraddlingTheUpdateKeepsItsEarlierLines(t *testing.T) {
	inZone(t, "UTC") // the build before: every time in UTC
	e := newEnv(t)
	e.turns(0, "r1", "r2")
	expect(t, e.flush("sp1", Options{}), Sent, 2, 1)
	before := e.hs.content["conversation:sp1"]
	if !strings.Contains(before, `"timestamp":"2026-10-24T09:00:00Z"}`) {
		t.Fatalf("segment 1 not in UTC:\n%s", before)
	}

	inZone(t, "Europe/Paris") // the update
	e.turns(2, "r3")
	expect(t, e.flush("sp1", Options{Force: true}), Sent, 1, 2)
	for range 3 {
		e.tick()
	}
	if len(e.hs.retains) != 2 {
		t.Errorf("sent again: %+v", e.hs.retains[2:])
	}
	if got := e.hs.content["conversation:sp1"]; got != before {
		t.Errorf("segment 1 changed:\n%s\nwas\n%s", got, before)
	}
	part := e.hs.content[PartID("conversation:sp1", 2)]
	if !strings.Contains(part, `"content":"turn r3","timestamp":"2026-10-24T11:02:00+02:00"}`) {
		t.Errorf("the turn after the update:\n%s", part)
	}
	e.hs.expectEachOnce(t, "conversation:sp1", "r1", "r2", "r3")
}

// Two PCs sent the session's segment 1 in UTC (the build before), B's,
// with a turn of its own, replacing A's. After the update A's look reads
// B's document: A's records are there, each line matched at its instant
// whatever offset it was written with, so nothing is sent again (a byte
// match on the new offset would send r1 and r2 a second time).
func TestALookAfterTheUpdateFindsLinesSentInUTC(t *testing.T) {
	inZone(t, "UTC")
	a := newEnv(t)
	a.f.MachineID = "m1"
	a.turns(0, "r1", "r2")
	b := a.otherPC()
	a.copyTo(b)
	b.turns(2, "b3")
	a.hs.hide = map[string]bool{"conversation:sp1": true}
	expect(t, a.flush("sp1", Options{}), Sent, 2, 1)
	expect(t, b.flush("sp1", Options{}), Sent, 3, 1)
	a.hs.hide = nil
	if m := a.hs.docs["conversation:sp1"]["machine_id"]; m != "m2" {
		t.Fatalf("B's segment 1 did not replace A's: %s", m)
	}

	inZone(t, "Europe/Paris")
	sent := len(a.hs.retains)
	for range 2 {
		expect(t, a.tick(), Nothing, 0, 0)
	}
	if len(a.hs.retains) != sent {
		t.Errorf("records sent before the update sent again: %+v", a.hs.retains[sent:])
	}
	if len(a.replaces()) != 0 {
		t.Errorf("A's segment 1 not confirmed: %+v", a.replaces())
	}
	a.hs.expectEachOnce(t, "conversation:sp1", "r1", "r2", "b3")
}

// A line is found at its instant only: the same words at another time
// are not the record.
func TestHoldsRecordMatchesTheInstantNotTheBytes(t *testing.T) {
	r := turnsAt(time.Date(2026, 11, 11, 23, 44, 5, 0, time.UTC))[0]
	for text, want := range map[string]bool{
		`{"role":"user","content":"turn u1","timestamp":"2026-11-11T23:44:05Z"}`:      true,
		`{"role":"user","content":"turn u1","timestamp":"2026-11-12T00:44:05+01:00"}`: true,
		`{"role":"user","content":"turn u1","timestamp":"2026-11-11T18:44:05-05:00"}`: true,
		`{"role":"user","content":"turn u1","timestamp":"2026-11-12T23:44:05Z"}` + "\n" +
			`{"role":"user","content":"turn u1","timestamp":"2026-11-11T23:44:05Z"}`: true,
		`{"role":"user","content":"turn u1","timestamp":"2026-11-11T23:44:05+01:00"}`: false,
		`{"role":"user","content":"turn u1","timestamp":"2026-11-12T23:44:05Z"}`:      false,
		`{"role":"user","content":"turn u1","timestamp":"bad"}`:                       false,
		`{"role":"user","content":"turn u1"}`:                                         false,
	} {
		if got := holdsRecord(text, r, false); got != want {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
	if !holdsRecord(`{"role":"user","content":"turn u1","timestamp":"2027-01-01T00:00:00+09:00"}`, r, true) {
		t.Error("a clamped record is matched without its time")
	}
}

// A date-only front matter is the local midnight of the day it names
// (fileimport.FrontmatterDate parses it in the machine's zone): sent with
// that zone's offset it stays that calendar day, west and east of UTC. In
// UTC it was the day before east of UTC.
func TestADateOnlyImportStaysItsDay(t *testing.T) {
	for zone, want := range map[string]string{
		"America/Los_Angeles": "2026-07-01T00:00:00-07:00",
		"America/New_York":    "2026-07-01T00:00:00-04:00",
		"Europe/Paris":        "2026-07-01T00:00:00+02:00",
		"Asia/Tokyo":          "2026-07-01T00:00:00+09:00",
	} {
		t.Run(zone, func(t *testing.T) {
			inZone(t, zone)
			parsed := time.Date(2026, 7, 1, 0, 0, 0, 0, localZone()).UTC() // as FrontmatterDate gives it on that machine
			item, _ := ImportItem("claude-memory", ImportFile{DocumentID: "import:x", Project: "billing", Date: parsed})
			raw, _ := json.Marshal(item)
			var wire struct {
				Timestamp string `json:"timestamp"`
			}
			_ = json.Unmarshal(raw, &wire)
			if wire.Timestamp != want {
				t.Errorf("sent %s, want %s", wire.Timestamp, want)
			}
		})
	}
}
