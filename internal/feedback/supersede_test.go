package feedback

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Supersessions finds the retire lines with a note that name the memory,
// across months, and the memories a note retired; it ignores shows, a
// retire without a note (a retirement no correction replaced), another
// memory's lines and torn ones.
func TestSupersessionsReadsTheRetireLinesOfAMemoryAndOfItsNote(t *testing.T) {
	dir := t.TempDir()
	j := NewJournal(dir, common)
	for _, e := range []Event{
		{Kind: "shows", Path: PathStore, Items: []Item{{ID: "m1"}}, Note: "note:n0"},
		{Kind: KindRetire, IDs: []string{"m1"}, Verdict: "outdated", Outcome: "invalidated", Note: "note:n1"},
		{Kind: KindRetire, IDs: []string{"m1"}, Verdict: "outdated", Outcome: "invalidated"},
		{Kind: KindRetire, IDs: []string{"m2"}, Verdict: "wrong", Outcome: "invalidated", Note: "note:n1"},
		{Kind: KindRetire, IDs: []string{"m3"}, Verdict: "wrong", Outcome: "invalidated", Note: "note:n2"},
		{Kind: KindUnhide, IDs: []string{"m1"}, Outcome: "restored"},
	} {
		if err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	// an older month's retirement, and a torn line naming m1
	old := filepath.Join(dir, "journal-2026-01.jsonl")
	if err := os.WriteFile(old, []byte(`{"schema":1,"kind":"retire","session":"s0","ids":["m1"],"verdict":"wrong","note":"note:n9"}`+"\n"+`{"schema":1,"kind":"retire","ids":["m1"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Supersessions(dir, "m1", "note:n1")
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, e := range s.By {
		notes = append(notes, e.Note+"/"+e.Verdict)
	}
	if !slices.Equal(notes, []string{"note:n9/wrong", "note:n1/outdated"}) {
		t.Errorf("by %v", notes)
	}
	if !slices.Equal(s.Replaced, []string{"m1", "m2"}) {
		t.Errorf("replaced %v", s.Replaced)
	}
	if s, err := Supersessions(dir, "m4", ""); err != nil || len(s.By)+len(s.Replaced) != 0 {
		t.Errorf("a memory never retired: %+v %v", s, err)
	}
	if s, err := Supersessions(filepath.Join(dir, "missing"), "m1", "note:n1"); err != nil || len(s.By)+len(s.Replaced) != 0 {
		t.Errorf("no journal: %+v %v", s, err)
	}
}

// The month files are read line by line whatever a line's length: a
// retire line of about 100 KB (a long correction) and a last retire line
// without its newline (a write in progress, or a file cut short) are both
// read.
func TestSupersessionsReadsLongAndUnterminatedLines(t *testing.T) {
	line := func(id, note, extra string) string {
		return `{"schema":1,"kind":"retire","session":"s0","ids":["` + id + `"],"verdict":"outdated","note":"` + note + `","correction":"` + extra + `"}`
	}
	for _, tc := range []struct {
		name, content, id, want string
	}{
		{"a 100 KB line", line("m1", "note:long", strings.Repeat("x", 100_000)) + "\n" + line("m1", "note:after", "") + "\n", "m1", "note:long,note:after"},
		{"a last line without newline", line("m2", "note:first", "") + "\n" + line("m2", "note:last", ""), "m2", "note:first,note:last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "journal-2026-12.jsonl"), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := Supersessions(dir, tc.id, "")
			var notes []string
			for _, e := range s.By {
				notes = append(notes, e.Note)
			}
			if err != nil || strings.Join(notes, ",") != tc.want {
				t.Errorf("notes %v (err %v), want %s", notes, err, tc.want)
			}
		})
	}
}
