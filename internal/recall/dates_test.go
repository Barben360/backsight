package recall

import (
	"context"
	"testing"
	"time"
)

// dated answers one observation per case, its source facts listed, and
// searches at now, asking for the facts as the hooks do.
func datedSearch(t *testing.T, now time.Time) map[string]Hit {
	t.Helper()
	obs := `{"results":[
		{"id":"repeated","text":"Block 9 is the last open block.","type":"observation","tags":["project:p"],"occurred_start":"2026-11-19T10:00:00Z","mentioned_at":"2026-12-08T09:00:00Z","source_fact_ids":["f1","f2"],"scores":{"reranker":0.9}},
		{"id":"newer-source","text":"The export runs nightly.","type":"observation","tags":["project:p"],"occurred_start":"2026-11-10T10:00:00Z","mentioned_at":"2026-12-07T09:00:00Z","source_fact_ids":["f3","f4"],"scores":{"reranker":0.8}},
		{"id":"undated","text":"Deploys use the blue pool.","type":"observation","tags":["project:p"],"mentioned_at":"2026-11-30T09:00:00Z","source_fact_ids":["f5"],"scores":{"reranker":0.7}},
		{"id":"broken","text":"Dates nobody can read.","type":"observation","tags":["project:p"],"occurred_start":"soon","mentioned_at":"yesterday","source_fact_ids":["f6"],"scores":{"reranker":0.6}}],
		"source_facts":{
			"f1":{"tags":["kind:state"],"occurred_start":"2026-11-19T10:00:00Z","mentioned_at":"2026-11-19T10:00:00Z"},
			"f2":{"tags":["kind:state"],"mentioned_at":"2026-12-08T09:00:00Z"},
			"f3":{"tags":["kind:decision"],"occurred_start":"2026-11-10T10:00:00Z","mentioned_at":"2026-11-10T10:00:00Z"},
			"f4":{"tags":["kind:decision"],"occurred_start":"2026-11-21T10:00:00Z","mentioned_at":"2026-12-07T09:00:00Z"},
			"f5":{"tags":["kind:convention"],"mentioned_at":"2026-11-30T09:00:00Z"},
			"f6":{"tags":["kind:convention"],"occurred_start":"later"}},
		"source_facts_truncated":false}`
	var bodies []string
	eng := kindsEngine(t, obs, `{"results":[]}`, &bodies)
	eng.Now = func() time.Time { return now }
	res := eng.Search(context.Background(), Query{Queries: []string{"q"}, Current: "p", Provenance: true})
	got := map[string]Hit{}
	for _, h := range res.Hits {
		got[h.ID] = h
	}
	if len(got) != 4 {
		t.Fatalf("hits %+v", res.Hits)
	}
	return got
}

// Each memory shows one date: when it happened, which a later mention of
// its facts does not move; the mention date, marked, only when the server
// has no event date; nothing when no date reads.
func TestHitsShowWhenTheyHappened(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	got := datedSearch(t, now)
	for id, want := range map[string]struct {
		label     string
		mentioned bool
	}{
		"repeated":     {"2026-11-19, 2w ago", false},          // mentioned again on 12-08: still the event's date
		"newer-source": {"2026-11-21, 2w ago", false},          // a source fact happened after the observation's own date
		"undated":      {"mentioned 2026-11-30, 8d ago", true}, // no event date anywhere
		"broken":       {"", false},                            // nothing readable: no 0001-01-01
	} {
		h := got[id]
		if h.DateLabel() != want.label || h.Mentioned != want.mentioned {
			t.Errorf("%s: label %q mentioned %v, want %q %v", id, h.DateLabel(), h.Mentioned, want.label, want.mentioned)
		}
	}
	if !got["broken"].Date.IsZero() || got["broken"].Age != "" {
		t.Errorf("an unreadable date left %+v", got["broken"])
	}
	// the date the tie-break reads is the one shown
	if want := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC); !got["repeated"].Date.Equal(want) {
		t.Errorf("date %v, want %v", got["repeated"].Date, want)
	}
}

// The day is the reading machine's: the zone of its clock.
func TestDateLabelIsInTheReadersZone(t *testing.T) {
	at := time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)
	sydney := time.FixedZone("AEDT", 11*3600)
	for _, c := range []struct {
		now       time.Time
		mentioned bool
		want      string
	}{
		{time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC), false, "2026-11-30, 8d ago"},
		{time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC).In(sydney), false, "2026-12-01, 8d ago"},
		{time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC), true, "mentioned 2026-11-30, 8d ago"},
		{time.Date(2026, 11, 30, 20, 30, 0, 0, time.UTC), false, "2026-11-30, 30m ago"},
		{time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC), false, "2026-11-30"}, // a planned date ahead: no age
	} {
		if got := DateLabel(at, c.mentioned, c.now); got != c.want {
			t.Errorf("now %v mentioned %v: %q, want %q", c.now, c.mentioned, got, c.want)
		}
	}
	if got := DateLabel(time.Time{}, true, time.Now()); got != "" {
		t.Errorf("no date reads %q", got)
	}
}

// A date-only event, which the server keeps at midnight UTC (extracted
// without a time of day), reads as its own day in a zone west of UTC, not
// the evening before; a timed event keeps the reader's day. The hit's
// label reads it the same way.
func TestDateOnlyEventReadsItsOwnDayWestOfUTC(t *testing.T) {
	la := time.FixedZone("PST", -8*3600)
	now := time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC).In(la)
	dateOnly := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	if got := DateLabel(dateOnly, false, now); got != "2026-11-30, 8d ago" {
		t.Errorf("date only: %q, want 2026-11-30, 8d ago", got)
	}
	if got := DateLabel(time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC), false, now); got != "2026-11-29, 8d ago" {
		t.Errorf("timed: %q, want the reader's day 2026-11-29", got)
	}
	obs := `{"results":[{"id":"d","text":"Shipped the export.","type":"observation","tags":["project:p"],"occurred_start":"2026-11-30T00:00:00Z","scores":{"reranker":0.9}}],"source_facts":{},"source_facts_truncated":false}`
	var bodies []string
	eng := kindsEngine(t, obs, `{"results":[]}`, &bodies)
	eng.Now = func() time.Time { return now }
	res := eng.Search(context.Background(), Query{Queries: []string{"q"}, Current: "p"})
	if len(res.Hits) != 1 || res.Hits[0].DateLabel() != "2026-11-30, 8d ago" {
		t.Errorf("hit %+v", res.Hits)
	}
}

// EventDate is §7's choice, for every caller (the tie-break included).
func TestEventDate(t *testing.T) {
	d := func(day int) time.Time { return time.Date(2026, 11, day, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		own, source, mentioned time.Time
		want                   time.Time
		isMention              bool
	}{
		{d(10), d(19), d(30), d(19), false},
		{d(19), d(10), d(30), d(19), false},
		{time.Time{}, d(12), d(30), d(12), false},
		{time.Time{}, time.Time{}, d(30), d(30), true},
		{time.Time{}, time.Time{}, time.Time{}, time.Time{}, false},
	} {
		got, mention := EventDate(c.own, c.source, c.mentioned)
		if !got.Equal(c.want) || mention != c.isMention {
			t.Errorf("EventDate(%v, %v, %v) = %v %v, want %v %v", c.own, c.source, c.mentioned, got, mention, c.want, c.isMention)
		}
	}
}
