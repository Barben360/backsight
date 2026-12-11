package views

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/metrics"
	"github.com/Barben360/backsight/internal/telemetry"
)

// A language of recall.by_lang reads by its name, on a page as in stats --dev: the known codes by their English
// name, the group of undetected prompts in words, any other code as it is.
func TestLanguageName(t *testing.T) {
	for code, want := range map[string]string{"en": "English", "fr": "French", "zh": "Chinese", "unknown": "language not detected", "xx": "xx"} {
		if got := LanguageName(code); got != want {
			t.Errorf("LanguageName(%q) = %q, want %q", code, got, want)
		}
	}
	m := metrics.Metric{Extra: map[string]any{"by_lang": map[string]any{"fr": map[string]any{"num": int64(3), "den": int64(4)}}}}
	d, _ := metrics.DefOf("recall.by_lang")
	if lines := ExtraLines(d, m); len(lines) != 1 || !strings.HasPrefix(lines[0], "French: ") {
		t.Errorf("the extra lines of recall.by_lang %q, want one for French", lines)
	}
}

// used.by_source reads one line per source and path in a fixed order of
// sources, each at the top ranks with the smallest change it can show when
// it has one, then at any rank; then every show at any rank, then each
// project at the top ranks. A cell without a show at the top ranks says
// none there; the words never print a source's key.
func TestBySourceLines(t *testing.T) {
	stat := func(num, den int64, value, mdc any) map[string]any {
		return map[string]any{"num": num, "den": den, "value": value, "mdc": mdc}
	}
	m := metrics.Metric{Extra: map[string]any{
		"top_rank": int64(8),
		"by_source": map[string]any{
			"unknown":           map[string]any{"search": map[string]any{"all": stat(0, 2, 0.0, nil), "top8": stat(0, 2, 0.0, nil)}},
			"conversation":      map[string]any{"search": map[string]any{"all": stat(40, 300, 0.1333, 0.08), "top8": stat(30, 210, 0.1429, 0.0956)}, "prompt": map[string]any{"all": stat(1, 4, 0.25, nil), "top8": stat(1, 4, 0.25, nil)}},
			"conversation+note": map[string]any{"search": map[string]any{"all": stat(1, 1, 1.0, nil), "top8": stat(0, 0, nil, nil)}},
		},
		"all_ranks":  stat(41, 307, 0.1336, 0.079),
		"by_project": map[string]any{"beta": stat(1, 6, 0.1667, nil), "alpha": stat(30, 210, 0.1429, 0.0956), "unknown": stat(0, 1, 0.0, nil)},
	}}
	d, _ := metrics.DefOf("used.by_source")
	want := []string{
		"from conversations, added to the prompt: 1 of 4 (25 %) at ranks 1 to 8; 1 of 4 (25 %) at any rank",
		"from conversations, Claude's search: 30 of 210 (14 %) at ranks 1 to 8, smallest change it can show 10 pts; 40 of 300 (13 %) at any rank",
		"from conversations and notes, Claude's search: none at ranks 1 to 8; 1 of 1 (100 %) at any rank",
		"source not recorded, Claude's search: 0 of 2 (0 %) at ranks 1 to 8; 0 of 2 (0 %) at any rank",
		"every source, any rank: 41 of 307 (13 %)",
		"project alpha, ranks 1 to 8: 30 of 210 (14 %), smallest change it can show 10 pts",
		"project beta, ranks 1 to 8: 1 of 6 (17 %)",
		"no project recorded, ranks 1 to 8: 0 of 1 (0 %)",
	}
	got := ExtraLines(d, m)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, k := range []string{"conversation", "note", "conversation+note", "subagent", "other", "unknown"} {
		if w := MemorySourceWords[k]; w == "" || w == k {
			t.Errorf("source %q has no plain words (%q)", k, w)
		}
	}
}

// used.by_kind reads one line per kind, the bank's kinds in a fixed order,
// any other after them, unknown last, each at the top ranks with the
// smallest change it can show when it has one, then at any rank; then
// every show at any rank. The words never print a kind's key alone.
func TestByKindLines(t *testing.T) {
	stat := func(num, den int64, value, mdc any) map[string]any {
		return map[string]any{"num": num, "den": den, "value": value, "mdc": mdc}
	}
	m := metrics.Metric{Extra: map[string]any{
		"top_rank": int64(8),
		"by_kind": map[string]any{
			"unknown":  map[string]any{"all": stat(0, 2, 0.0, nil), "top8": stat(0, 2, 0.0, nil)},
			"state":    map[string]any{"all": stat(5, 100, 0.05, 0.1386), "top8": stat(4, 60, 0.0667, 0.1789)},
			"decision": map[string]any{"all": stat(1, 1, 1.0, nil), "top8": stat(0, 0, nil, nil)},
			"habit":    map[string]any{"all": stat(1, 3, 0.3333, nil), "top8": stat(1, 3, 0.3333, nil)},
		},
		"all_ranks": stat(7, 106, 0.066, 0.1346),
	}}
	d, _ := metrics.DefOf("used.by_kind")
	want := []string{
		"decisions: none at ranks 1 to 8; 1 of 1 (100 %) at any rank",
		"states: 4 of 60 (7 %) at ranks 1 to 8, smallest change it can show 18 pts; 5 of 100 (5 %) at any rank",
		"kind habit: 1 of 3 (33 %) at ranks 1 to 8; 1 of 3 (33 %) at any rank",
		"kind not recorded: 0 of 2 (0 %) at ranks 1 to 8; 0 of 2 (0 %) at any rank",
		"every kind, any rank: 7 of 106 (7 %)",
	}
	if got := ExtraLines(d, m); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// bank.churn adds one line per kind of the memories retired, hidden or
// forgotten, in the same order, with the shows and uses they had before.
func TestChurnByKindLines(t *testing.T) {
	m := metrics.Metric{Extra: map[string]any{
		"retire": int64(2), "hide": int64(1), "forget": int64(1), "unhide": int64(0),
		"by_kind": map[string]any{
			"unknown": map[string]any{"retired": int64(1), "shown": int64(0), "credited": int64(0)},
			"state":   map[string]any{"retired": int64(3), "shown": int64(12), "credited": int64(1)},
			"pitfall": map[string]any{"retired": int64(1), "shown": int64(1), "credited": int64(0)},
		},
	}}
	d, _ := metrics.DefOf("bank.churn")
	want := []string{
		"pitfalls: 1 retired, after 1 show and 0 uses",
		"states: 3 retired, after 12 shows and 1 use",
		"kind not recorded: 1 retired, after 0 shows and 0 uses",
	}
	if got := ExtraLines(d, m); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Every key the time-to-recall funnel carries, and every state of a
// never-extracted session, has a plain word of its own (Word falls back to
// the key itself, which a person must not read as a snake_case name).
func TestFunnelAndNeverExtractedWordsCoverEveryKey(t *testing.T) {
	for _, k := range metrics.FunnelKeys {
		if w := FunnelWords[k]; w == "" || (w == k && k != "sent") { // "sent" is its own plain word
			t.Errorf("funnel key %q has no plain word (%q)", k, w)
		}
	}
	for _, k := range metrics.NeverStates {
		if w := NeverExtractedWords[k]; w == "" || w == k {
			t.Errorf("never-extracted state %q has no plain word (%q)", k, w)
		}
	}
	if len(FunnelWords) != len(metrics.FunnelKeys) {
		t.Errorf("FunnelWords has %d words for %d funnel keys", len(FunnelWords), len(metrics.FunnelKeys))
	}
}

// Every status a doctor history day can read, and the tag of an old scan,
// has a plain word of its own.
func TestDoctorHistoryAndScanWords(t *testing.T) {
	for _, k := range metrics.DayStatuses {
		if w := DayStatusWords[k]; w == "" || (w == k && k != "ok") {
			t.Errorf("day status %q has no plain word (%q)", k, w)
		}
	}
	if len(DayStatusWords) != len(metrics.DayStatuses) {
		t.Errorf("DayStatusWords has %d words for %d statuses", len(DayStatusWords), len(metrics.DayStatuses))
	}
	if w := TagWords["old_scan"]; w == "" || w == "old_scan" {
		t.Errorf("old_scan has no plain word (%q)", w)
	}
}

// Every state of a memory's origin has a plain word of its own.
func TestOriginWordsCoverEveryState(t *testing.T) {
	for _, k := range metrics.OriginStates {
		if w := OriginWords[k]; w == "" || w == k {
			t.Errorf("origin state %q has no plain word (%q)", k, w)
		}
	}
	if len(OriginWords) != len(metrics.OriginStates) {
		t.Errorf("OriginWords has %d words for %d states", len(OriginWords), len(metrics.OriginStates))
	}
}

// Every reason a recall can get nothing has a plain word of its own: the
// replacer would otherwise leave the code (snake_case, or "error") raw.
func TestEmptyWordsCoverEveryReason(t *testing.T) {
	for _, k := range []string{"no_candidates", "below_floor", "all_seen", "capped", "error", "unknown"} {
		if w := EmptyWords.Replace(k); w == "" || w == k {
			t.Errorf("empty reason %q has no plain word (%q)", k, w)
		}
	}
}

// Every verdict a turn can declare has a word of its own: confirmed is
// not read as "not understood", nor as used.
func TestDeclaredWordsCoverEveryVerdict(t *testing.T) {
	seen := map[string]string{}
	for _, v := range []string{"used", "confirmed", "none", "wrong", "outdated", "invalid"} {
		w, ok := DeclaredWords[v]
		if !ok || w == "" {
			t.Errorf("verdict %q has no word", v)
		}
		if other, dup := seen[w]; dup {
			t.Errorf("verdicts %q and %q share the word %q", other, v, w)
		}
		seen[w] = v
	}
}

// A latency range reads the same whether the view computed it or JSON
// carried it, the open bucket as "over".
func TestRangeMSReadsBothForms(t *testing.T) {
	var decoded struct{ R []any }
	if err := json.Unmarshal([]byte(`{"R":[1000,2000]}`), &decoded); err != nil {
		t.Fatal(err)
	}
	var open struct{ R []any }
	if err := json.Unmarshal([]byte(`{"R":[5000,null]}`), &open); err != nil {
		t.Fatal(err)
	}
	lo, hi := int64(250), int64(500)
	for _, c := range []struct {
		name string
		v    any
		want string
	}{
		{"computed", &[2]*int64{&lo, &hi}, "250–500 ms"},
		{"decoded", decoded.R, "1.0–2.0 s"},
		{"decoded open", open.R, "over 5.0 s"},
	} {
		l, h, ok := RangeMS(metrics.Metric{Extra: map[string]any{"r": c.v}}, "r")
		if !ok || RangeText(l, h) != c.want {
			t.Errorf("%s: %d %v %v, text %q, want %q", c.name, l, h, ok, RangeText(l, h), c.want)
		}
	}
	for _, v := range []any{nil, (*[2]*int64)(nil), []any{"x", 1.0}, []any{1.0}, "1-2"} {
		if _, _, ok := RangeMS(metrics.Metric{Extra: map[string]any{"r": v}}, "r"); ok {
			t.Errorf("%v read as a range", v)
		}
	}
}

// A document set aside reads the design's two words, and the one the design
// has no word for says what to do: the pages and the CLI share this map.
func TestIgnoredWordsAreTheDesigns(t *testing.T) {
	want := map[string]string{
		"too_large":       "over the 1 MiB cap",
		"not_valid":       "not valid",
		"unknown_version": "written by a newer backsight: update this PC",
	}
	if len(IgnoredWords) != len(want) {
		t.Errorf("IgnoredWords has %d words, want %d: %v", len(IgnoredWords), len(want), IgnoredWords)
	}
	for k, w := range want {
		if got := IgnoredWords[k]; got != w {
			t.Errorf("%s reads %q, want %q", k, got, w)
		}
	}
}

// notes.stored reads its refusals by reason, in words, the most frequent
// first; the saved and updated stores add no line. Every reason the binary
// records has its words.
func TestNotesStoredReasonLine(t *testing.T) {
	d, _ := metrics.DefOf("notes.stored")
	m := metrics.Metric{Extra: map[string]any{
		"by_result": map[string]int64{"saved": 9, "updated": 1, "refused": 6},
		"by_reason": map[string]int64{"secret": 1, "no_project": 4, "unknown": 1},
	}}
	want := "refused: no project named in a shared directory 4, a secret 1, reason not recorded 1"
	if got := ExtraLines(d, m); len(got) != 1 || got[0] != want {
		t.Errorf("lines %q, want %q", got, want)
	}
	// what the secret refusals found, under the name the refusal gives it
	m.Extra["by_secret_kind"] = map[string]int64{"github_token": 1, "high_entropy": 3, "unknown": 2}
	if got := ExtraLines(d, m); len(got) != 2 || got[0] != want || got[1] != "looked like a secret: high_entropy 3, kind not recorded 2, github_token 1" {
		t.Errorf("lines %q", got)
	}
	m.Extra["by_secret_kind"] = map[string]int64{}
	m.Extra["by_reason"] = map[string]int64{}
	if got := ExtraLines(d, m); len(got) != 0 {
		t.Errorf("no refusal: lines %q", got)
	}
	for _, k := range append(slices.Clone(telemetry.StoreReasons), "unknown") {
		if w := StoreReasonWords[k]; w == "" || w == k && k != "other" {
			t.Errorf("reason %q has no words", k)
		}
	}
}
