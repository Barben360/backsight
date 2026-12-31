package harness

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/transcript"
)

// vibe_conversations.go's ledger: block 6, https://github.com/Barben360/backsight/issues/508.
func init() {
	vibeOwns("vibe_conversations.go", vibePart{over: true,
		done: []string{"Conversations", "SessionOf", "Size", "Open", "ReadConversation", "Subagents", "AgentType"}})
}

// Block 6 is over: no stub of vibe_conversations.go is left.
func TestVibeConversationsHaveNoStubs(t *testing.T) {
	if p := vibeParts["vibe_conversations.go"]; !p.over || len(p.stubs) != 0 {
		t.Errorf("vibe_conversations.go: over %v, stubs %v", p.over, p.stubs)
	}
}

// vibeStoreFixture is the shipped block-1 store: the basic run's whole
// unified store (C15 §8), one turn, minor 10. Shipped as session/, it is
// laid out under a temp home's unified/<id>/ by vibeStoreAt for reading.
const vibeStoreFixture = "../testdata/vibe/3.2.9/session"

const vibeFixtureSession = "bcd64888-1c5b-4b27-ad73-82d228501201"

// vibeStoreAt lays a fixture store under a temp home's unified layout
// (conversation paths are <home>/logs/session/unified/<id> folders) and
// returns its conversation path.
func vibeStoreAt(t *testing.T, fixture, id string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "logs", "session", "unified", id)
	copyDir(t, fixture, dir)
	return dir
}

// SessionOf is the folder name under a unified store, "" outside one.
func TestVibeSessionOf(t *testing.T) {
	v := Vibe{}
	dir := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	if got := v.SessionOf(dir); got != vibeFixtureSession {
		t.Errorf("the store folder: %q", got)
	}
	if got := v.SessionOf(filepath.Join(dir, "CURRENT")); got != vibeFixtureSession {
		t.Errorf("a file under it: %q", got)
	}
	for _, p := range []string{"/x/unified/../etc", "/x/other/s", "relative.jsonl", ""} {
		if got := v.SessionOf(p); got != "" {
			t.Errorf("%q: %q, want none", p, got)
		}
	}
}

// The shipped store reads: the user's turn, the assistant's reply, the
// eight hook notices counted, nothing unknown, the session id, the cwd
// and the timestamps from the store.
func TestVibeReadsTheShippedStore(t *testing.T) {
	dir := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	v := Vibe{}
	n, err := v.Size(dir)
	if err != nil || n == 0 {
		t.Fatalf("Size: %d, %v", n, err)
	}
	rc, err := v.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.Consumed != n {
		t.Errorf("consumed %d, size %d", st.Consumed, n)
	}
	if len(st.UnknownLines) != 0 || st.BadLines != 0 {
		t.Errorf("stats %+v", st)
	}
	if st.Unknown["notice"] != 8 {
		t.Errorf("notices counted %d, want 8 (stats %+v)", st.Unknown["notice"], st.Unknown)
	}
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2 (user, assistant)", len(recs))
	}
	u, a := recs[0], recs[1]
	if u.SessionID != vibeFixtureSession || a.SessionID != vibeFixtureSession {
		t.Errorf("session ids %q, %q", u.SessionID, a.SessionID)
	}
	if u.CWD != "/tmp/vibe-spike/project" {
		t.Errorf("cwd %q", u.CWD)
	}
	if len(u.Turns) != 1 || u.Turns[0].Role != "user" || u.Turns[0].Content != "Spike run basic: say hello and stop." {
		t.Errorf("user record %+v", u.Turns)
	}
	if len(a.Turns) != 1 || a.Turns[0].Role != "assistant" || a.Turns[0].Content != "hello from the fake model (request 0)" {
		t.Errorf("assistant record %+v", a.Turns)
	}
	if want := time.UnixMilli(1798578703115).UTC(); !u.Timestamp.Equal(want) {
		t.Errorf("user timestamp %v, want %v", u.Timestamp, want)
	}
	if u.End <= u.Start || a.End <= a.Start || a.Start < u.End {
		t.Errorf("offsets %d..%d, %d..%d", u.Start, u.End, a.Start, a.End)
	}
}

// A read from mid-stream takes the records from that offset on, with the
// cwd still from the store (Open's reader knows its folder).
func TestVibeReadsFromMidStream(t *testing.T) {
	dir := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	v := Vibe{}
	full, err := v.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	all, _, err := v.ReadConversation(full, 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("full read: %d records, %v", len(all), err)
	}
	_ = full.Close()
	from := all[1].Start // the assistant record's line
	rc, err := v.Open(dir, from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, from)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Turns[0].Role != "assistant" {
		t.Fatalf("mid-stream: %+v", recs)
	}
	if recs[0].CWD != "/tmp/vibe-spike/project" {
		t.Errorf("mid-stream cwd %q", recs[0].CWD)
	}
	if recs[0].Start != from {
		t.Errorf("mid-stream start %d, want %d", recs[0].Start, from)
	}
	if st.Consumed <= from {
		t.Errorf("consumed %d from %d", st.Consumed, from)
	}
}

// A resumed session is ONE document: the b6-resume store (run b6-resume,
// started under --session-id then continued by --resume with a second
// prompt) reads as one conversation of four records — both turns, one
// session id — not two conversations.
func TestVibeResumeIsOneDocument(t *testing.T) {
	const resumeFixture = "../testdata/vibe/3.2.9/session-resume"
	const resumeSession = "b6e50000-0000-4000-8000-000000000006"
	dir := vibeStoreAt(t, resumeFixture, resumeSession)
	v := Vibe{}
	if got := v.SessionOf(dir); got != resumeSession {
		t.Errorf("SessionOf %q", got)
	}
	rc, err := v.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.UnknownLines) != 0 || st.BadLines != 0 || len(st.Unknown) != 0 {
		t.Errorf("stats %+v (no hooks ran, so no notices)", st)
	}
	if len(recs) != 4 {
		t.Fatalf("%d records, want 4 (two turns): %+v", len(recs), recs)
	}
	want := []struct{ role, text string }{
		{"user", "B6 run b6-resume: first prompt, say hello and stop."},
		{"assistant", "hello from the fake model (request 0)"},
		{"user", "B6 run b6-resume: second prompt, say hello and stop."},
		{"assistant", "hello from the fake model (request 1)"},
	}
	for i, w := range want {
		if recs[i].SessionID != resumeSession {
			t.Errorf("record %d session %q", i, recs[i].SessionID)
		}
		if len(recs[i].Turns) != 1 || recs[i].Turns[0].Role != w.role || recs[i].Turns[0].Content != w.text {
			t.Errorf("record %d: %+v, want %s %q", i, recs[i].Turns, w.role, w.text)
		}
	}
	// the second turn continues the first: timestamps increase, offsets too
	if !recs[2].Timestamp.After(recs[0].Timestamp) || recs[2].Start <= recs[0].Start {
		t.Errorf("the second turn does not continue the first: %+v", recs)
	}
	// mid-stream: from the second turn's first record, the rest reads
	rc2, err := v.Open(dir, recs[2].Start)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc2.Close() }()
	rest, _, err := v.ReadConversation(rc2, recs[2].Start)
	if err != nil {
		t.Fatal(err)
	}
	if len(rest) != 2 || rest[0].Turns[0].Content != want[2].text {
		t.Errorf("mid-stream rest %+v", rest)
	}
}

// The b3-callruled store (session-toolcall/): the model's memory_search
// call through run_typescript reads as ONE action with its input for
// attribution, correlated by the toolCallId the hook payloads carry; the
// answer (state.output) never becomes a turn; the hook notices are
// counted, not turned.
func TestVibeReadsTheToolCallStore(t *testing.T) {
	dir := vibeStoreAt(t, "../testdata/vibe/3.2.9/session-toolcall", "b5d8e80f-aa12-ac92-d1b9-b8e005da67d8")
	v := Vibe{}
	rc, err := v.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3 (user, action, assistant): %+v", len(recs), recs)
	}
	if st.Unknown["notice"] != 8 {
		t.Errorf("notices %d, want 8", st.Unknown["notice"])
	}
	if len(st.UnknownLines) != 0 || st.BadLines != 0 {
		t.Errorf("stats %+v", st)
	}
	if recs[0].Turns[0].Content != "B3 run b3-callruled: say hello and stop." {
		t.Errorf("user turn %+v", recs[0].Turns)
	}
	eff := recs[1]
	if len(eff.Turns) != 1 || eff.Turns[0].Role != "action" || eff.Turns[0].Content != "mcp_backsight.memory_search spike" {
		t.Errorf("action turn %+v", eff.Turns)
	}
	if len(eff.Tools) != 1 {
		t.Fatalf("tools %+v", eff.Tools)
	}
	tu := eff.Tools[0]
	if tu.Name != "mcp_backsight.memory_search" {
		t.Errorf("tool name %q", tu.Name)
	}
	if tu.ID != "typescript:3:call_fake_ts:0:tool:0" {
		t.Errorf("tool id %q, want the hook payloads' tool_call_id", tu.ID)
	}
	if string(tu.Input["query"]) != `"spike"` {
		t.Errorf("input %v", tu.Input)
	}
	if recs[2].Turns[0].Content != "done after callfull" {
		t.Errorf("assistant turn %+v", recs[2].Turns)
	}
	for _, r := range recs {
		for _, turn := range r.Turns {
			if strings.Contains(turn.Content, "probe result") {
				t.Errorf("a tool output became a turn: %q", turn.Content)
			}
		}
	}
}

// The b4-sub store (session-sub/): the root lists as a conversation, the
// child folder does not (it is the root's report), Subagents finds it by
// its own listing-summary marker, and the child reads as its own
// conversation.
func TestVibeReadsTheSubagentStore(t *testing.T) {
	const rootID = "1da1eefb-ae6d-8504-aa5b-51a30828f0b7"
	const childID = "child-64fc103b3a23033621ccd38e"
	// lay the two sibling folders under one unified dir
	unified := filepath.Join(t.TempDir(), "logs", "session", "unified")
	copyDir(t, "../testdata/vibe/3.2.9/session-sub", unified)
	home := filepath.Dir(filepath.Dir(filepath.Dir(unified)))
	v := Vibe{}
	root := filepath.Join(unified, rootID)
	child := filepath.Join(unified, childID)

	got := v.Conversations(Env{Profile: home})
	if len(got) != 1 || got[0] != root {
		t.Errorf("conversations %v, want only the root %s", got, root)
	}
	subs := v.Subagents(root)
	if len(subs) != 1 || subs[0] != child {
		t.Errorf("subagents %v, want [%s]", subs, child)
	}
	if got := v.Subagents(child); len(got) != 0 {
		t.Errorf("the child has no children: %v", got)
	}
	if got := v.AgentType(child); got != "" {
		t.Errorf("agent type %q, want \"\" (known edge, #508)", got)
	}

	// the child reads as its own conversation: its report
	rc, err := v.Open(child, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("child records %d, want 2 (user, assistant): %+v", len(recs), recs)
	}
	if recs[0].SessionID != childID || recs[1].SessionID != childID {
		t.Errorf("child session ids %q, %q", recs[0].SessionID, recs[1].SessionID)
	}
	if recs[0].Turns[0].Content != "Say hello and stop." || recs[1].Turns[0].Content != "done after spawn" {
		t.Errorf("child turns %+v, %+v", recs[0].Turns, recs[1].Turns)
	}
	if st.Unknown["notice"] != 4 {
		t.Errorf("child notices %d, want 4", st.Unknown["notice"])
	}
	// The child folder has no meta.json: its cwd comes from its own
	// listing-summary's entry.metadata.cwd (review round 1, NIT).
	for _, r := range recs {
		if r.CWD != "/tmp/vibe-spike/project" {
			t.Errorf("child record cwd %q, want the listing-summary's /tmp/vibe-spike/project", r.CWD)
		}
	}

	// the root reads as its own conversation too
	rc2, err := v.Open(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc2.Close() }()
	rootRecs, _, err := v.ReadConversation(rc2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rootRecs) == 0 || rootRecs[0].SessionID != rootID {
		t.Errorf("root records %+v", rootRecs)
	}
}

// The b4-huge store (session-huge/, minimal derived): the user message
// holds ONLY the prompt — the 200 KB of hook context lives in notice
// entries (counted, never turned) and in the checkpoint chunks (not
// read). This is the attribution contract on recorded evidence.
func TestVibeReadsTheHugeStoreRedaction(t *testing.T) {
	dir := vibeStoreAt(t, "../testdata/vibe/3.2.9/session-huge", "bf3b6424-9635-e9dc-2398-ffc7199df0e9")
	v := Vibe{}
	rc, err := v.Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	recs, st, err := v.ReadConversation(rc, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("%d records, want 2 (user, assistant): %+v", len(recs), recs)
	}
	if recs[0].Turns[0].Content != "B4 run b4-huge: say hello and stop." {
		t.Errorf("user turn %+v", recs[0].Turns)
	}
	if recs[1].Turns[0].Content != "hello from the fake model (request 0)" {
		t.Errorf("assistant turn %+v", recs[1].Turns)
	}
	if st.Unknown["notice"] != 3 {
		t.Errorf("notices %d, want 3 (the hook context's trace)", st.Unknown["notice"])
	}
	for _, r := range recs {
		for _, turn := range r.Turns {
			if strings.Contains(turn.Content, "LINE PA") || strings.Contains(turn.Content, "Added context") {
				t.Errorf("hook context became a turn: %.80q", turn.Content)
			}
		}
	}
}

// The derived gzip store (session-gzip/): reads exactly like the plain
// session/ store, from 0 and mid-stream — the done-when's compressed
// fixture row on shipped evidence.
func TestVibeReadsTheGzipFixture(t *testing.T) {
	plain := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	gz := vibeStoreAt(t, "../testdata/vibe/3.2.9/session-gzip", vibeFixtureSession)
	v := Vibe{}
	wantN, err := v.Size(plain)
	if err != nil {
		t.Fatal(err)
	}
	gotN, err := v.Size(gz)
	if err != nil {
		t.Fatalf("gzip fixture Size: %v", err)
	}
	if gotN != wantN {
		t.Errorf("gzip size %d, plain %d", gotN, wantN)
	}
	read := func(dir string, from int64) []transcript.Record {
		rc, err := v.Open(dir, from)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		recs, _, err := v.ReadConversation(rc, from)
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
	all := read(plain, 0)
	if len(all) != 2 {
		t.Fatalf("plain records %d", len(all))
	}
	for _, tc := range []struct {
		name string
		from int64
		want int
	}{{"from 0", 0, 2}, {"mid-stream", all[1].Start, 1}} {
		got := read(gz, tc.from)
		want := read(plain, tc.from)
		if len(got) != tc.want || len(got) != len(want) {
			t.Errorf("%s: %d records, want %d", tc.name, len(got), tc.want)
			continue
		}
		for i := range got {
			if got[i].Turns[0].Content != want[i].Turns[0].Content || got[i].Start != want[i].Start || got[i].End != want[i].End {
				t.Errorf("%s record %d differs: %+v vs %+v", tc.name, i, got[i], want[i])
			}
		}
	}
}

// A store whose CURRENT names a format or minor this reader does not
// understand is refused, never misread (0104 D6).
func TestVibeRefusesUnknownStoreMinors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs", "session", "unified", "aaaaaaaa-0000-4000-8000-000000000001")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(current string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "CURRENT"), []byte(current), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := Vibe{}
	write(`{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":99}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "minor 99") {
		t.Errorf("minor 99: %v", err)
	}
	if _, err := v.Open(dir, 0); err == nil {
		t.Error("minor 99 opened")
	}
	write(`{"generation":"0000000000000001","store_format":"other/v9","store_format_minor":1}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "other/v9") {
		t.Errorf("foreign format: %v", err)
	}
	// The floor: minors below 10 are unknown to this reader too (D6
	// refuses unknown minors rather than misreading) — including an absent
	// store_format_minor, which decodes as 0 (the wheel restores such
	// pre-delta pointers as minor 1; this reader refuses them, the author
	// may rule reading them later).
	write(`{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":1}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "before this reader's 10") {
		t.Errorf("minor 1: %v", err)
	}
	write(`{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":9}`)
	if _, err := v.Open(dir, 0); err == nil || !strings.Contains(err.Error(), "before this reader's 10") {
		t.Errorf("minor 9: %v", err)
	}
	write(`{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1"}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "before this reader's 10") {
		t.Errorf("absent minor: %v", err)
	}
	write(`not json`)
	if _, err := v.Size(dir); err == nil {
		t.Error("bad CURRENT accepted")
	}
}

// A store's names are data, not path sources: CURRENT's generation and
// the manifest's chunk names are validated against the wheel's own
// formats (digits; the bare 64-hex digest of _storage.py's
// _CHUNK_FILE_PATTERN) before they are joined into paths, so a corrupted
// or hostile store cannot read outside its folder.
func TestVibeRefusesEscapingStoreNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs", "session", "unified", "aaaaaaaa-0000-4000-8000-000000000002")
	if err := os.MkdirAll(filepath.Join(dir, "generations", "0000000000000001"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "chunks"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(current, manifest string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "CURRENT"), []byte(current), 0o600); err != nil {
			t.Fatal(err)
		}
		if manifest != "" {
			if err := os.WriteFile(filepath.Join(dir, "generations", "0000000000000001", "manifest.json"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	v := Vibe{}
	const good = `{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":10}`
	// A generation that escapes the generations folder.
	write(`{"generation":"../../outside","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":10}`, "")
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "generation") {
		t.Errorf("escaping generation: %v", err)
	}
	if _, err := v.Open(dir, 0); err == nil {
		t.Error("escaping generation opened")
	}
	// A chunk name that escapes the chunks folder — with a real, valid
	// file at the escaped location, so the refusal is not an absent-file
	// error but the validation's.
	escaped := filepath.Join(dir, "chunks", "..", "..", "outside.json")
	if err := os.WriteFile(escaped, []byte(`[{"type":"message","role":"user","content":[{"type":"text","text":"hi"}]}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	write(good, `{"projection_state":{"chunks":["../../outside"]},"session_id":"aaaaaaaa-0000-4000-8000-000000000002","generation":"0000000000000001"}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "not a sha256 digest") {
		t.Errorf("escaping chunk name: %v", err)
	}
	if _, err := v.Open(dir, 0); err == nil {
		t.Error("escaping chunk name opened")
	}
	// A short name is refused too (the wheel's pattern is exactly 64 hex).
	write(good, `{"projection_state":{"chunks":["abc"]},"session_id":"aaaaaaaa-0000-4000-8000-000000000002","generation":"0000000000000001"}`)
	if _, err := v.Size(dir); err == nil || !strings.Contains(err.Error(), "not a sha256 digest") {
		t.Errorf("short chunk name: %v", err)
	}
}

// Unknown entry types are counted for doctor, never fatal; bad lines are
// counted bad; a line past vibeLineMax is skipped and counted.
func TestVibeReadConversationCountsUnknownAndBad(t *testing.T) {
	defer func(old int) { vibeLineMax = old }(vibeLineMax)
	vibeLineMax = 256
	lines := []string{
		`{"type":"message","role":"user","content":[{"type":"text","text":"hi"}],"createdAt":1000,"sessionId":"s1","id":"m1"}`,
		`{"type":"weird","id":"w1"}`,
		`not json`,
		`{"type":"message","role":"user","content":[{"type":"text","text":"` + strings.Repeat("x", 300) + `"}],"createdAt":2000}`,
		`{"type":"message","role":"assistant","content":[{"type":"text","text":"yo"}],"createdAt":3000,"outcome":{"type":"committed"}}`,
		`{"type":"message","role":"assistant","content":[{"type":"text","text":"rejected"}],"createdAt":4000,"outcome":{"type":"discarded"}}`,
		// An outcome left out reads as a reply: the wheel restores such an
		// entry settled ("a published entry is never retracted",
		// _projection.py's rebase docstring) — review round 1, NIT 1.
		`{"type":"message","role":"assistant","content":[{"type":"text","text":"settled"}],"createdAt":5000}`,
		"", // empty line: skipped
	}
	raw := strings.Join(lines, "\n") + "\n"
	recs, st, err := (Vibe{}).ReadConversation(bytes.NewReader([]byte(raw)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.Unknown["weird"] != 1 || len(st.UnknownLines) != 1 || st.UnknownLines[0].Type != "weird" {
		t.Errorf("unknown: %+v", st)
	}
	if st.BadLines != 2 { // the non-JSON line and the over-long one
		t.Errorf("bad lines %d, want 2 (stats %+v)", st.BadLines, st)
	}
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3 (the discarded reply is skipped, the outcome-absent one reads): %+v", len(recs), recs)
	}
	if recs[0].Turns[0].Content != "hi" || recs[1].Turns[0].Content != "yo" || recs[2].Turns[0].Content != "settled" {
		t.Errorf("records %+v", recs)
	}
	if recs[0].SessionID != "s1" {
		t.Errorf("session id %q", recs[0].SessionID)
	}
}

// A tool call is one action with its input for attribution; the answer
// (state.output) is not read; notices are counted, not turned.
func TestVibeReadConversationToolCalls(t *testing.T) {
	lines := []string{
		`{"type":"message","role":"user","content":[{"type":"text","text":"search"}],"createdAt":1000,"sessionId":"s1","id":"m1"}`,
		`{"type":"effect","id":"e1","createdAt":1100,"sessionId":"s1","detail":{"kind":"tool","toolName":"mcp_backsight.memory_search","input":{"query":"spike"}},"state":{"output":{"text":"the answer"}}}`,
		`{"type":"notice","id":"n1","createdAt":1200,"detail":{"kind":"hook_run_started","scope":"pre_tool"}}`,
		`{"type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"createdAt":1300,"sessionId":"s1","id":"a1","outcome":{"type":"committed"}}`,
	}
	raw := strings.Join(lines, "\n") + "\n"
	recs, st, err := (Vibe{}).ReadConversation(strings.NewReader(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("%d records, want 3: %+v", len(recs), recs)
	}
	eff := recs[1]
	if len(eff.Turns) != 1 || eff.Turns[0].Role != "action" || eff.Turns[0].Content != "mcp_backsight.memory_search spike" {
		t.Errorf("action turn %+v", eff.Turns)
	}
	if len(eff.Tools) != 1 || eff.Tools[0].Name != "mcp_backsight.memory_search" || eff.Tools[0].ID != "e1" {
		t.Errorf("tools %+v", eff.Tools)
	}
	if string(eff.Tools[0].Input["query"]) != `"spike"` {
		t.Errorf("input %v", eff.Tools[0].Input)
	}
	if st.Unknown["notice"] != 1 {
		t.Errorf("notice counted %d", st.Unknown["notice"])
	}
	for _, r := range recs {
		for _, turn := range r.Turns {
			if strings.Contains(turn.Content, "the answer") {
				t.Errorf("a tool output became a turn: %q", turn.Content)
			}
		}
	}
}

// Injected parts never become turns, by either mark the store writes
// (meta.vibe.injected, the wheel's INJECTED_META_KEY; _meta.vibe.hookContext).
func TestVibeReadConversationStripsInjectedParts(t *testing.T) {
	lines := []string{
		`{"type":"message","role":"user","createdAt":1000,"sessionId":"s1","id":"m1","content":[` +
			`{"type":"text","text":"the user's words"},` +
			`{"type":"text","text":"hook context A","meta":{"vibe.injected":true}},` +
			`{"type":"text","text":"hook context B","_meta":{"vibe.hookContext":true}}` +
			`]}`,
	}
	recs, _, err := (Vibe{}).ReadConversation(strings.NewReader(strings.Join(lines, "\n")+"\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Turns[0].Content != "the user's words" {
		t.Errorf("records %+v", recs)
	}
}

// A gzip chunk (minor 11+) reads as its decompressed bytes, from 0 and
// mid-stream: the derived store gives the same records as the plain one.
func TestVibeReadsGzipChunks(t *testing.T) {
	plain := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	gz := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	// replace the projection chunk with its gzip form under the same
	// digest name (the digest is of the uncompressed bytes) and bump
	// CURRENT's minor to 11.
	curRaw, err := os.ReadFile(filepath.Join(gz, "CURRENT"))
	if err != nil {
		t.Fatal(err)
	}
	var cur map[string]any
	if err := json.Unmarshal(curRaw, &cur); err != nil {
		t.Fatal(err)
	}
	cur["store_format_minor"] = 11
	curRaw, _ = json.Marshal(cur)
	if err := os.WriteFile(filepath.Join(gz, "CURRENT"), curRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	mRaw, err := os.ReadFile(filepath.Join(gz, "generations", cur["generation"].(string), "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		ProjectionState struct {
			Chunks []string `json:"chunks"`
		} `json:"projection_state"`
	}
	if err := json.Unmarshal(mRaw, &m); err != nil {
		t.Fatal(err)
	}
	for _, name := range m.ProjectionState.Chunks {
		path := filepath.Join(gz, "chunks", name+".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".gz", buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	v := Vibe{}
	want, err := v.Size(plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Size(gz)
	if err != nil {
		t.Fatalf("gzip Size: %v", err)
	}
	if got != want {
		t.Errorf("gzip size %d, plain %d", got, want)
	}
	read := func(dir string, from int64) []transcript.Record {
		rc, err := v.Open(dir, from)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		recs, _, err := v.ReadConversation(rc, from)
		if err != nil {
			t.Fatal(err)
		}
		return recs
	}
	all := read(plain, 0)
	if len(all) != 2 {
		t.Fatalf("plain records %d", len(all))
	}
	from := all[1].Start
	for _, tc := range []struct {
		name string
		from int64
		want int
	}{{"from 0", 0, 2}, {"mid-stream", from, 1}} {
		recs := read(gz, tc.from)
		if len(recs) != tc.want {
			t.Errorf("%s: %d records, want %d", tc.name, len(recs), tc.want)
			continue
		}
		plainRecs := read(plain, tc.from)
		for i := range recs {
			if recs[i].Turns[0].Content != plainRecs[i].Turns[0].Content || recs[i].Start != plainRecs[i].Start {
				t.Errorf("%s record %d: %+v vs %+v", tc.name, i, recs[i], plainRecs[i])
			}
		}
	}
}

// A stream past vibeStreamMax is refused (a bomb never fills memory).
func TestVibeRefusesOversizedStream(t *testing.T) {
	defer func(old int64) { vibeStreamMax = old }(vibeStreamMax)
	vibeStreamMax = 64
	dir := vibeStoreAt(t, vibeStoreFixture, vibeFixtureSession)
	if _, err := (Vibe{}).Size(dir); err == nil || !strings.Contains(err.Error(), "past 64") {
		t.Errorf("oversized stream: %v", err)
	}
}

// Conversations lists the root stores of a home, sorted, skipping
// subagent folders (their listing-summary names a parent), folders
// without a CURRENT pointer, invalid ids and symlinks.
func TestVibeConversationsListsRootStores(t *testing.T) {
	home := t.TempDir()
	unified := filepath.Join(home, "logs", "session", "unified")
	mk := func(id, parent string, current bool) string {
		t.Helper()
		dir := filepath.Join(unified, id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if current {
			if err := os.WriteFile(filepath.Join(dir, "CURRENT"), []byte(`{"generation":"0000000000000001","store_format":"mistral.vibe.unified-session-store/v1","store_format_minor":10}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ls := `{"entry":{"metadata":{"parent_session_id":` + func() string {
			if parent == "" {
				return `null`
			}
			return `"` + parent + `"`
		}() + `}}}`
		if err := os.WriteFile(filepath.Join(dir, "listing-summary.json"), []byte(ls), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	rootB := mk("bbbbbbbb-0000-4000-8000-000000000002", "", true)
	rootA := mk("aaaaaaaa-0000-4000-8000-000000000001", "", true)
	child := mk("child-64fc103b3a23033621ccd38e", "aaaaaaaa-0000-4000-8000-000000000001", true)
	mk("cccccccc-0000-4000-8000-000000000003", "", false) // no CURRENT: a partial write
	if err := os.MkdirAll(filepath.Join(unified, "not a valid id!"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A reparse point the listing must not follow: a symlink on Unix, a
	// directory junction on Windows. A real symlink needs the
	// SeCreateSymbolicLinkPrivilege there, which a non-admin host may not
	// grant; a junction needs none, and Go reports both as non-directories —
	// the very thing Conversations filters on.
	link := filepath.Join(unified, "dddddddd-0000-4000-8000-000000000004")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/j", link, rootA).CombinedOutput(); err != nil {
			t.Fatalf("junction %s: %v %s", link, err, out)
		}
	} else if err := os.Symlink(rootA, link); err != nil {
		t.Fatal(err)
	}
	v := Vibe{}
	got := v.Conversations(Env{Profile: home})
	want := []string{rootA, rootB}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("conversations %v, want %v", got, want)
	}
	// Subagents lists the root's children; AgentType is "" for now.
	subs := v.Subagents(rootA)
	if len(subs) != 1 || subs[0] != child {
		t.Errorf("subagents %v, want [%s]", subs, child)
	}
	if got := v.Subagents(rootB); len(got) != 0 {
		t.Errorf("rootB subagents %v", got)
	}
	if got := v.AgentType(child); got != "" {
		t.Errorf("agent type %q, want \"\" (known edge, #508)", got)
	}
	if got := v.SessionOf(child); got != "child-64fc103b3a23033621ccd38e" {
		t.Errorf("child SessionOf %q", got)
	}
}

// copyDir copies a directory tree (the fixture stores are small).
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

var _ = io.Discard // io is used by the Open signature's readers in tests above
