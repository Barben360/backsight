package transcript

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

func read(t *testing.T, name string, from int64) ([]Record, Stats) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	recs, st, err := Read(bytes.NewReader(raw[from:]), from)
	if err != nil {
		t.Fatal(err)
	}
	return recs, st
}

type flat struct{ uuid, role, content string }

func flatten(recs []Record) []flat {
	var out []flat
	for _, r := range recs {
		for _, tn := range r.Turns {
			out = append(out, flat{r.UUID, tn.Role, tn.Content})
		}
	}
	return out
}

func TestNormalise2_1_310(t *testing.T) {
	recs, st := read(t, "session-2.1.310.jsonl", 0)
	want := []flat{
		{"u1", "user", "Why does the billing export fail on large months?"},
		{"a1", "assistant", "Let me look at the exporter."},
		{"a1", "action", "Read /home/u/work/billing/export.go"},
		{"a2", "action", "Bash go test ./..."},
		{"a2", "action", "Grep /home/u/work/billing"}, // path comes before pattern (C04 key order)
		{"a2", "action", "TodoWrite"},
		{"u4", "user", "OK, raise the page size to 5000 and keep the cursor pagination."},
		{"a3", "assistant", "Done: page size 5000, cursor pagination kept."},
	}
	got := flatten(recs)
	if len(got) != len(want) {
		t.Fatalf("got %d turns:\n%v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("turn %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	all := ""
	for _, f := range got {
		all += f.content
	}
	for _, leak := range []string{"secret reasoning", "thousands of lines", "subagent chatter", "Caveat: meta", "continued from a previous", "Injected context", "/clear"} {
		if strings.Contains(all, leak) {
			t.Errorf("kept %q", leak)
		}
	}
	if st.Unknown["attachment"] != 1 || st.Unknown["ai-title"] != 1 || st.Unknown["permission-mode"] != 1 || st.BadLines != 1 {
		t.Errorf("stats %+v", st)
	}
	r := recs[0]
	if r.SessionID != "s-310" || r.CWD != "/home/u/work/billing" || !r.Timestamp.Equal(time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("record fields %+v", r)
	}
}

// A line still being written is not consumed: the next read resumes there.
func TestPartialLastLineAndResume(t *testing.T) {
	raw, _ := os.ReadFile("testdata/session-2.1.310.jsonl")
	recs, st := read(t, "session-2.1.310.jsonl", 0)
	last := recs[len(recs)-1]
	if st.Consumed >= int64(len(raw)) || !strings.HasPrefix(string(raw[st.Consumed:]), `{"type":"user","uuid":"u5"`) {
		t.Fatalf("consumed %d of %d: rest %q", st.Consumed, len(raw), raw[st.Consumed:])
	}
	if string(raw[last.Start:last.End]) == "" || !strings.Contains(string(raw[last.Start:last.End]), `"uuid":"a3"`) {
		t.Errorf("byte range of a3 wrong: %q", raw[last.Start:last.End])
	}
	// Resuming after a3 yields nothing new until the partial line completes.
	more, st2 := read(t, "session-2.1.310.jsonl", last.End)
	if len(more) != 0 || st2.Consumed != st.Consumed {
		t.Errorf("resume: %v %+v", more, st2)
	}
	// Resuming from u4 yields exactly u4 and a3.
	var u4 Record
	for _, r := range recs {
		if r.UUID == "u4" {
			u4 = r
		}
	}
	tail, _ := read(t, "session-2.1.310.jsonl", u4.Start)
	if len(tail) != 2 || tail[0].UUID != "u4" || tail[1].UUID != "a3" {
		t.Errorf("tail %v", tail)
	}
}

func TestNormalise2_1_128(t *testing.T) {
	recs, st := read(t, "session-2.1.128.jsonl", 0)
	got := flatten(recs)
	if len(got) != 3 || got[0].content != "Remember: always use pnpm in my repos." || got[1].content != "Noted, pnpm everywhere." {
		t.Fatalf("%v", got)
	}
	action := got[2].content
	if !strings.HasPrefix(action, "WebFetch https://example.com/") || len(action) != len("WebFetch ")+100 {
		t.Errorf("target must be capped at 100 chars: %q (%d)", action, len(action))
	}
	if st.Unknown["summary"] != 1 {
		t.Errorf("%+v", st)
	}
}

func TestEmptyInput(t *testing.T) {
	recs, st, err := Read(strings.NewReader(""), 0)
	if err != nil || len(recs) != 0 || st.Consumed != 0 {
		t.Errorf("%v %+v %v", recs, st, err)
	}
}

// A secret at the 100-character cut must not leak its prefix.
func TestActionRedactedBeforeTheCut(t *testing.T) {
	key := "gh" + "p_" + strings.Repeat("a1B2c3D4e5F6", 3)
	cmd := strings.Repeat("x", 90) + " " + key
	line := `{"type":"assistant","uuid":"a1","sessionId":"s","timestamp":"2026-10-24T09:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash","input":{"command":"` + cmd + `"}}]}}` + "\n"
	recs, _, err := Read(strings.NewReader(line), 0)
	if err != nil || len(recs) != 1 {
		t.Fatal(err)
	}
	got := recs[0].Turns[0].Content
	if strings.Contains(got, "a1B2c3") || strings.Contains(got, "gh"+"p_") {
		t.Errorf("token prefix leaked: %q", got)
	}
}

func TestTimestampsMissingOrMalformedKeepTheRecord(t *testing.T) {
	in := `{"type":"user","uuid":"u1","sessionId":"s","timestamp":"2026-10-24T09:00:00+02:00","message":{"role":"user","content":"first"}}
{"type":"user","uuid":"u2","sessionId":"s","timestamp":"yesterday","message":{"role":"user","content":"malformed"}}
{"type":"user","uuid":"u3","sessionId":"s","message":{"role":"user","content":"missing"}}
`
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 3 || st.BadLines != 0 {
		t.Fatalf("%d records, %+v, %v", len(recs), st, err)
	}
	want := time.Date(2026, 10, 24, 7, 0, 0, 0, time.UTC) // +02:00 normalised to UTC
	for _, r := range recs {
		if !r.Timestamp.Equal(want) || r.Timestamp.Location() != time.UTC {
			t.Errorf("%s: %v", r.UUID, r.Timestamp)
		}
	}
}

// An oversized line is skipped and counted; the records after it are read.
func TestOversizedLineIsSkipped(t *testing.T) {
	old := maxLine
	maxLine = 200
	t.Cleanup(func() { maxLine = old })
	big := `{"type":"user","uuid":"big","sessionId":"s","timestamp":"2026-10-24T09:00:00Z","message":{"role":"user","content":"` + strings.Repeat("x", 500) + `"}}`
	in := big + "\n" + `{"type":"user","uuid":"u2","sessionId":"s","timestamp":"2026-10-24T09:01:00Z","message":{"role":"user","content":"after"}}` + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 1 || recs[0].UUID != "u2" || st.BadLines != 1 || st.Consumed != int64(len(in)) {
		t.Errorf("%v %+v %v", recs, st, err)
	}
}

func TestMultiBlockAssistantRecord(t *testing.T) {
	in := `{"type":"assistant","uuid":"a1","sessionId":"s","timestamp":"2026-10-24T09:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"one"},{"type":"tool_use","name":"Read","input":{"file_path":"/a"}},{"type":"text","text":"two"}]}}` + "\n"
	recs, _, _ := Read(strings.NewReader(in), 0)
	got := flatten(recs)
	if len(got) != 2 || got[0].content != "one\ntwo" || got[1].content != "Read /a" {
		t.Errorf("%v", got)
	}
}

func TestToolUsesAreKept(t *testing.T) {
	in := `{"type":"assistant","uuid":"a1","sessionId":"s","timestamp":"2026-10-24T09:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t7","name":"mcp__hindsight__hindsight_ingest_document","input":{"title":"Décision : x","content":"y"}}]}}` + "\n"
	recs, _, _ := Read(strings.NewReader(in), 0)
	if len(recs) != 1 || len(recs[0].Tools) != 1 {
		t.Fatalf("%+v", recs)
	}
	tu := recs[0].Tools[0]
	if tu.ID != "t7" || tu.Name != "mcp__hindsight__hindsight_ingest_document" || string(tu.Input["title"]) != `"Décision : x"` {
		t.Errorf("%+v", tu)
	}
}

// Only types outside Known are unknown lines, each with the offset after it.
func TestUnknownLinesAndTheCursor(t *testing.T) {
	in := `{"type":"ai-title"}` + "\n" + `{"type":"new-a"}` + "\n" + `{"type":"user","uuid":"u","message":{"role":"user","content":"hi"}}` + "\n" + `{"type":"new-b"}` + "\n"
	_, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(st.UnknownLines) != 2 {
		t.Fatalf("%+v %v", st.UnknownLines, err)
	}
	mid := st.UnknownLines[0].End
	if got := st.UnknownBefore(mid); got["new-a"] != 1 || got["new-b"] != 0 {
		t.Errorf("before %d: %v", mid, got)
	}
	if got := st.UnknownBefore(st.Consumed); got["new-a"] != 1 || got["new-b"] != 1 || got["ai-title"] != 0 {
		t.Errorf("all: %v", got)
	}
}

func TestRecordsCarryTheirEntrypoint(t *testing.T) {
	in := `{"type":"queue-operation","operation":"enqueue"}
{"type":"user","uuid":"u1","sessionId":"s","cwd":"/w","entrypoint":"sdk-cli","timestamp":"2026-10-24T09:00:00Z","message":{"role":"user","content":"run the digest"}}
`
	recs, _, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 1 || recs[0].Entrypoint != "sdk-cli" {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := Entrypoint(strings.NewReader(in)); got != "sdk-cli" {
		t.Errorf("Entrypoint = %q", got)
	}
	if got := Entrypoint(strings.NewReader(`{"type":"user","uuid":"u1"}` + "\n")); got != "" {
		t.Errorf("no entrypoint: got %q", got)
	}
}

// LastReply reads a subagent's transcript (all sidechain): the last
// assistant message with text, not a later one with only a tool call.
func TestLastReplyOfASubagentTranscript(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"user","isSidechain":true,"uuid":"1","timestamp":"2026-10-25T10:00:00Z","cwd":"/w/billing","message":{"role":"user","content":"Look at the export."}}`,
		`{"type":"assistant","isSidechain":true,"uuid":"2","timestamp":"2026-10-25T10:01:00Z","cwd":"/w/billing","message":{"role":"assistant","content":[{"type":"text","text":"Reading."},{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/w/x"}}]}}`,
		`{"type":"assistant","isSidechain":true,"uuid":"3","timestamp":"2026-10-25T10:05:00Z","cwd":"/w/billing","message":{"role":"assistant","content":[{"type":"text","text":"The export pages by 200."},{"type":"text","text":"Fixed in exporter.go."}]}}`,
		`{"type":"assistant","isSidechain":true,"uuid":"4","timestamp":"2026-10-25T10:06:00Z","cwd":"/w/billing","message":{"role":"assistant","content":[{"type":"tool_use","id":"t2","name":"Done","input":{}}]}}`,
		`not json`,
	}, "\n") + "\n"
	got := LastReply(strings.NewReader(in))
	if got.Text != "The export pages by 200.\nFixed in exporter.go." || got.CWD != "/w/billing" || !got.At.Equal(time.Date(2026, 10, 25, 10, 5, 0, 0, time.UTC)) {
		t.Errorf("%+v", got)
	}
	if got := LastReply(strings.NewReader(`{"type":"user","message":{"role":"user","content":"hi"}}` + "\n")); got.Text != "" {
		t.Errorf("no reply: %+v", got)
	}
}

func TestAgentTranscriptsAndScans(t *testing.T) {
	agent := `{"type":"user","isSidechain":true,"uuid":"p","cwd":"/w/a","message":{"role":"user","content":"Fix it."}}
{"type":"assistant","isSidechain":true,"uuid":"e","cwd":"/w/a","message":{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Bash","input":{"command":"git worktree add /tmp/x"}}]}}
`
	if recs, _, _ := Read(strings.NewReader(agent), 0); len(recs) != 0 {
		t.Errorf("Read kept sidechain records: %d", len(recs))
	}
	recs, _, err := ReadAgent(strings.NewReader(agent))
	if err != nil || len(recs) != 2 || recs[1].Tools[0].Name != "Bash" {
		t.Fatalf("ReadAgent: %+v %v", recs, err)
	}
	var seen []string
	Scan(strings.NewReader(agent), []string{"worktree"}, func(r Record) bool { seen = append(seen, r.UUID); return true })
	if len(seen) != 1 || seen[0] != "e" {
		t.Errorf("Scan matched %v", seen)
	}
	main := `{"type":"summary"}
{"type":"user","isSidechain":true,"cwd":"/side","message":{"role":"user","content":"x"}}
{"type":"user","uuid":"u","cwd":"/home/u/src/a","message":{"role":"user","content":"go"}}
`
	if got := FirstCWD(strings.NewReader(main)); got != "/home/u/src/a" {
		t.Errorf("FirstCWD %q", got)
	}
}

// The records Claude Code writes for Artifacts (October 2026) carry state,
// links and titles, no conversation: they are known, never a format change.
func TestArtifactRecordsAreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"artifact-autoreact-ledger","v":"1","sessionId":"s","artifacts":"{}"}`,
		`{"type":"artifact-comment-monitor","v":"1","sessionId":"s","artifacts":"{}"}`,
		`{"type":"frame-link","sessionId":"s","frameUrl":"https://claude.ai/artifact/x","title":"Wireframes","timestamp":"2026-10-25T18:05:08Z"}`,
		`{"type":"artifact-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["artifact-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// tools-used (October 2026) lists the tool names a session used, no
// conversation: known, never a format change.
func TestToolsUsedRecordsAreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"tools-used","tools":["mcp__plugin_backsight_memory__memory_search"],"sessionId":"s"}`,
		`{"type":"tools-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["tools-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// session-owner (account and organisation ids), history-suppression (why
// a restored history was hidden) and fork-context-ref (a forked
// subagent's parent pointer), seen November 2026, carry no conversation:
// known, never a format change.
func TestMetadataRecordsOfNovember2026AreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"session-owner","accountUuid":"a","organizationUuid":"o","sessionId":"s"}`,
		`{"type":"history-suppression","sessionId":"s","cause":"migration","ts":"2026-10-30T06:02:06.889Z"}`,
		`{"type":"fork-context-ref","agentId":"x","parentSessionId":"s","parentLastUuid":"u","contextLength":43}`,
		`{"type":"owner-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["owner-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// api-request-route (provider and credential kind), derived-from (the
// sessions one came from and how), data-flow-records and
// data-flow-incomplete (ids and tool names a response's data went
// through), seen December 2026 from Claude Code 2.1.3xx, carry no
// conversation: known, never a format change.
func TestMetadataRecordsOfDecember2026AreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"api-request-route","provider":"anthropic","credential":"login","sessionId":"s"}`,
		`{"type":"derived-from","v":1,"sessionId":"s","sessions":[{"type":"claude_code_session","id":"p","via":"compact"}]}`,
		`{"type":"data-flow-records","v":1,"sessionId":"s","records":[{"response_id":"r","listed":["x"],"tool_name":"Bash","tool_use_id":"t"}]}`,
		`{"type":"data-flow-incomplete","v":1,"sessionId":"s","codes":[3]}`,
		`{"type":"flow-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["flow-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// continued-in (the id of the session one went on in) and isolation-latch
// (which side of an isolation the session is on), reported from Claude
// Code 2.1.346, carry no conversation: known, never a format change.
func TestContinuedInAndIsolationLatchRecordsAreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"continued-in","timestamp":"2026-12-14T08:00:00.000Z","sessionId":"s","continuedInSessionId":"n"}`,
		`{"type":"isolation-latch","side":"x","sessionId":"s"}`,
		`{"type":"isolation-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["isolation-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// call-started, written from Claude Code 2.1.353, repeats a tool call the
// assistant record already holds (its toolUseId is the tool_use block's id,
// with the tool's name and input): no conversation of its own, known.
func TestCallStartedRecordsAreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"call-started","sessionId":"s","timestamp":"2026-12-16T08:00:00.000Z","toolUseId":"toolu_1","name":"Bash","input":{"command":"ls"},"promptUuid":"p","lastRowUuid":"r"}`,
		`{"type":"call-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["call-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// agent-setting, written from Claude Code 2.1.358 by a session started as a
// named agent, holds that agent's name and the session id: no conversation,
// known.
func TestAgentSettingRecordsAreKnown(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"agent-setting","agentSetting":"code-reviewer","sessionId":"s"}`,
		`{"type":"agent-next-thing","sessionId":"s"}`,
	}, "\n") + "\n"
	recs, st, err := Read(strings.NewReader(in), 0)
	if err != nil || len(recs) != 0 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got := st.UnknownBefore(st.Consumed); len(got) != 1 || got["agent-next-thing"] != 1 {
		t.Errorf("unknown: %v", got)
	}
}

// A tool call answered with an error keeps the answer's start, whatever
// comes between and whether it is a string or blocks; one answered without,
// or not at all, keeps none.
func TestToolCallsKeepTheirError(t *testing.T) {
	use := func(id string) string {
		return `{"type":"assistant","uuid":"a-` + id + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"memory_store","input":{"text":"x"}}]}}` + "\n"
	}
	result := func(id, content, isError string) string {
		return `{"type":"user","uuid":"r-` + id + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","content":` + content + isError + `}]}}` + "\n"
	}
	recs, _, err := Read(strings.NewReader(use("string")+use("stored")+use("blocks")+use("long")+use("false")+use("none")+
		result("blocks", `[{"type":"text","text":"no"},{"type":"text","text":"way"}]`, `,"is_error":true`)+
		result("stored", `"stored"`, "")+result("false", `"stored"`, `,"is_error":false`)+
		result("long", `"`+strings.Repeat("y", maxError+9)+`"`, `,"is_error":true`)+
		result("string", `"refused"`, `,"is_error":true`)), 0)
	if err != nil || len(recs) != 6 {
		t.Fatalf("%d records, %v", len(recs), err)
	}
	want := map[string]string{"string": "refused", "blocks": "no\nway", "long": strings.Repeat("y", maxError)}
	for _, r := range recs {
		if tu := r.Tools[0]; tu.Error != want[tu.ID] {
			t.Errorf("%s: error %q", tu.ID, tu.Error)
		}
	}
}
