package cli

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
)

// The memory server under Vibe (0104 D4, issue 507): each call's session
// from the hook-injected _backsight_session argument, never from the
// process, its environment or a by-pid record; the served schemas declare
// the argument; the pre_tool injector writes it.

const (
	vibeRoot  = "8c5097e5-d04e-a10b-ca71-c9fd3c85db12" // the recorded hook-injected session
	vibeChatA = "8c5097e5-0000-4000-8000-00000000000a"
	vibeChatB = "8c5097e5-0000-4000-8000-00000000000b"
	vibePID   = 6262 // a pid record of another session, never read on Vibe
)

// vibeMCP is the memory server of home as Vibe starts it (`mcp --harness
// vibe`), on the fake bank. Its parent pid holds a current by-pid record
// of another session, its environment names foreign markers
// (CODEX_SESSION_ID, CLAUDE_CODE_SESSION_ID, VIBE_SESSION) and the server
// was started with a session of its own: none may ever stand in for a
// call's own session — Vibe names it in each call's hook-injected
// argument (0104 D4), and a call naming none fails closed.
func vibeMCP(t *testing.T, home string) *mcp.ClientSession {
	t.Helper()
	dirs := pathsOf(home)
	if err := session.WriteLive(dirs.SessionsDir(), vibePID, session.Live{SessionID: "pid-session", Cwd: filepath.Join(home, "shop"), Project: "shop", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	cfg, sec, err := loadServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	eng, err := newEngine(cfg, sec)
	if err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		return map[string]string{"CODEX_SESSION_ID": "env-codex", "CLAUDE_CODE_SESSION_ID": "env-claude", "VIBE_SESSION": "1", "VIBE_SESSION_ID": "env-vibe"}[k]
	}
	deps := newMCPDeps(harness.Vibe{}, env, dirs, home, cfg, sec, eng, 0)
	deps.current = "billing"
	deps.parentPID = vibePID
	// Vibe's adapter reads no session from the environment (C15 §5).
	if deps.sessionID != "" {
		t.Fatalf("a Vibe server started with session %q", deps.sessionID)
	}
	// A session the process would hold: a call naming none must not fall
	// back on it — forCall replaces it with the call's own (none).
	deps.sessionID = "pid-session"
	srv := newMCPServer(deps)
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callVibe calls a memory tool as Vibe's hook-injected call carries it:
// the session in the arguments, no _meta (a stdio call carries none,
// C15 §5).
func callVibe(t *testing.T, cs *mcp.ClientSession, sid, name string, args map[string]any) (string, bool) {
	t.Helper()
	args = maps.Clone(args)
	if args == nil {
		args = map[string]any{}
	}
	if sid != "" {
		args[harness.VibeCallSessionArg] = sid
	}
	return callMeta(t, cs, nil, name, args)
}

// The recorded hook-injected call (block 1's spike: fixtures
// mcp/tools-call.hook-injected-session.json and hooks/pre_tool.inject-real.json)
// resolves its session: a call carrying the recorded id is that
// session's — its shows, its short ids, its record's project.
func TestVibeRecordedInjectedCallResolvesItsSession(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "vibe", "3.2.9", "mcp", "tools-call.hook-injected-session.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Params struct {
			Arguments map[string]any `json:"arguments"`
		} `json:"params"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	sid, _ := recorded.Params.Arguments[harness.VibeCallSessionArg].(string)
	if sid != vibeRoot {
		t.Fatalf("the recorded call names %q, want %q", sid, vibeRoot)
	}
	home := codexHome(t, map[string]string{vibeRoot: "billing"})
	cs := vibeMCP(t, home)
	showIn(t, home, vibeRoot, creditA)
	memories[creditA] = `{"id":"` + creditA + `","text":"PostgreSQL 16 stays.","type":"observation","tags":["project:billing"]}`
	retainStatus.Store(http.StatusServiceUnavailable) // notes stay queued, where the test reads them
	if out, isErr := callVibe(t, cs, sid, "memory_credit", map[string]any{"ids": []string{"aaaaaaaa"}}); isErr || !strings.HasPrefix(out, instructions.CreditLinePrefix) {
		t.Errorf("credit of the session's show: %v %s", isErr, out)
	}
	if out, isErr := callVibe(t, cs, sid, "memory_read", map[string]any{"id": "aaaaaaaa"}); isErr || !strings.Contains(out, "PostgreSQL 16 stays.") {
		t.Errorf("the session's short id: %v %s", isErr, out)
	}
	text := "Decision (2026-11-11): the session keeps PostgreSQL 16 for partial indexes."
	if out, isErr := callVibe(t, cs, sid, "memory_store", map[string]any{"kind": "decision", "text": text}); isErr {
		t.Fatalf("store: %s", out)
	}
	if n := queuedNote(t, home, text); n.Session != vibeRoot || n.Project != "billing" {
		t.Errorf("note filed under %q/%q, want the recorded session in billing", n.Session, n.Project)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"live":"call"`) || strings.Contains(tel, `"live":"record"`) {
		t.Errorf("telemetry:\n%s", tel)
	}
}

// Two sessions on one server process: each call sees its own session's
// shows, short ids, turn, project and pause, never the other's.
func TestTwoVibeSessionsOnOneServerNeverSeeEachOthersShows(t *testing.T) {
	home := codexHome(t, map[string]string{vibeChatA: "billing", vibeChatB: "shop"})
	cs := vibeMCP(t, home)
	showIn(t, home, vibeChatA, creditA)
	showIn(t, home, vibeChatB, creditB)
	memories[creditA] = `{"id":"` + creditA + `","text":"A's fact.","type":"observation","tags":["project:billing"]}`
	memories[creditB] = `{"id":"` + creditB + `","text":"B's fact.","type":"observation","tags":["project:shop"]}`
	for _, c := range []struct {
		sid, own, others string
	}{{vibeChatA, "aaaaaaaa", "bbbbbbbb"}, {vibeChatB, "bbbbbbbb", "aaaaaaaa"}} {
		if out, isErr := callVibe(t, cs, c.sid, "memory_credit", map[string]any{"ids": []string{c.others}}); !isErr || !strings.Contains(out, "not shown in this session") {
			t.Errorf("%s credited the other session's %s: %v %s", c.sid, c.others, isErr, out)
		}
		if out, isErr := callVibe(t, cs, c.sid, "memory_credit", map[string]any{"ids": []string{c.own}}); isErr || !strings.HasPrefix(out, instructions.CreditLinePrefix) {
			t.Errorf("%s: its own %s: %v %s", c.sid, c.own, isErr, out)
		}
		if out, isErr := callVibe(t, cs, c.sid, "memory_read", map[string]any{"id": c.others}); !isErr || !strings.Contains(out, "no memory "+c.others) {
			t.Errorf("%s read the other session's short id %s: %v %s", c.sid, c.others, isErr, out)
		}
	}
	// The recall line: under the call's session, its turn, its project,
	// Vibe's client.
	dir := pathsOf(home).FeedbackDir()
	_ = feedback.SetTurn(dir, vibeChatA, feedback.Turn{ID: "p-a", N: 1, At: time.Now()})
	_ = feedback.SetTurn(dir, vibeChatB, feedback.Turn{ID: "p-b", N: 1, At: time.Now()})
	recallAnswer = `[{"id":"m1","text":"fact","type":"observation","tags":["project:billing"],"scores":{"reranker":0.9}}]`
	callVibe(t, cs, vibeChatA, "memory_search", map[string]any{"queries": []string{"one"}})
	callVibe(t, cs, vibeChatB, "memory_search", map[string]any{"queries": []string{"two"}})
	got := map[string]string{}
	for _, e := range recallEvents(t, home) {
		got[e.Session] = e.Turn + "/" + e.Project + "/" + e.Client
	}
	if want := map[string]string{vibeChatA: "p-a/billing/" + harnessid.Vibe, vibeChatB: "p-b/shop/" + harnessid.Vibe}; !reflect.DeepEqual(got, want) {
		t.Errorf("recall lines %v, want %v", got, want)
	}
	// B paused: B's store is refused, A's goes on (the server knows which).
	_ = sessions(home).Update(vibeChatB, func(st *session.State) error { st.SetPaused(true, time.Now()); return nil })
	retainStatus.Store(http.StatusServiceUnavailable)
	if out, isErr := callVibe(t, cs, vibeChatB, "memory_store", map[string]any{"kind": "decision", "text": "Decision (2026-11-11): B keeps Redis 7."}); !isErr || !strings.Contains(out, "paused for this session") {
		t.Errorf("paused session stored: %v %s", isErr, out)
	}
	if out, isErr := callVibe(t, cs, vibeChatA, "memory_store", map[string]any{"kind": "decision", "text": "Decision (2026-11-11): A keeps Redis 7."}); isErr {
		t.Errorf("the other session's pause refused A: %s", out)
	}
}

// A Vibe call whose arguments carry no valid _backsight_session fails
// closed where the session matters, whatever else the server could find:
// its parent's by-pid record, its environment's foreign markers, the
// session it was started with, the only session recorded. Arguments the
// schema itself refuses (a non-string field, an undeclared one) never
// reach the handler: the server rejects them too.
func TestAVibeCallWithoutItsSessionFailsClosed(t *testing.T) {
	home := codexHome(t, map[string]string{vibeRoot: "billing"})
	cs := vibeMCP(t, home)
	showIn(t, home, vibeRoot, creditA)
	showIn(t, home, "pid-session", creditA)
	_ = feedback.SetTurn(pathsOf(home).FeedbackDir(), vibeRoot, feedback.Turn{ID: "p-1", N: 1, At: time.Now()})
	memories[creditA] = `{"id":"` + creditA + `","text":"PostgreSQL 16 stays.","type":"observation","tags":["project:billing"]}`
	recallAnswer = `[{"id":"m1","text":"fact","type":"observation","tags":["project:billing"],"scores":{"reranker":0.9}}]`
	with := func(extra, args map[string]any) map[string]any {
		merged := maps.Clone(extra)
		if merged == nil {
			merged = map[string]any{}
		}
		for k, v := range args {
			merged[k] = v
		}
		return merged
	}
	// Schema-valid arguments naming no session reach the handler, which
	// refuses where the session matters.
	for name, extra := range map[string]map[string]any{
		"no argument": {},
		"empty":       {harness.VibeCallSessionArg: ""},
		"not an id":   {harness.VibeCallSessionArg: "../" + vibeRoot},
	} {
		for _, args := range []map[string]any{{"ids": []string{"aaaaaaaa"}}, {"verdict": "none"}, verdict("wrong", "aaaaaaaa")} {
			if out, isErr := callMeta(t, cs, nil, "memory_credit", with(extra, args)); !isErr || out != noCallSession {
				t.Errorf("%s: credit %v: %v %q", name, args, isErr, out)
			}
		}
		if out, isErr := callMeta(t, cs, nil, "memory_read", with(extra, map[string]any{"id": "aaaaaaaa"})); !isErr || !strings.Contains(out, "no memory aaaaaaaa") {
			t.Errorf("%s: a short id resolved without a session: %v %s", name, isErr, out)
		}
		if out, isErr := callMeta(t, cs, nil, "memory_search", with(extra, map[string]any{"queries": []string{"x"}})); isErr || !strings.Contains(out, "m1") {
			t.Errorf("%s: search: %v %s", name, isErr, out)
		}
	}
	// Arguments the schema refuses are rejected before the handler:
	// fail-closed all the same.
	for name, extra := range map[string]map[string]any{
		"not a string":  {harness.VibeCallSessionArg: 42},
		"another field": {"session_id": vibeRoot},
	} {
		if out, isErr := callMeta(t, cs, nil, "memory_credit", with(extra, map[string]any{"ids": []string{"aaaaaaaa"}})); !isErr {
			t.Errorf("%s: credited: %s", name, out)
		}
		if out, isErr := callMeta(t, cs, nil, "memory_search", with(extra, map[string]any{"queries": []string{"x"}})); !isErr {
			t.Errorf("%s: searched: %s", name, out)
		}
	}
	if evs := recallEvents(t, home); len(evs) != 0 {
		t.Errorf("recall journaled without a session: %+v", evs)
	}
	// No store without the call's session: neither the recorded session's
	// pause nor its directory can be checked.
	retainStatus.Store(http.StatusServiceUnavailable)
	for name, extra := range map[string]map[string]any{"no argument": {}, "a bad id": {harness.VibeCallSessionArg: "../x"}} {
		args := with(extra, map[string]any{"kind": "decision", "text": "Decision (2026-11-11): keep 16."})
		if out, isErr := callMeta(t, cs, nil, "memory_store", args); !isErr || !retain.Refused(out) {
			t.Errorf("%s: stored: %v %s", name, isErr, out)
		}
	}
	if n := len(queuedNotes(t, home)); n != 0 {
		t.Errorf("%d notes queued without a session", n)
	}
	reasons := storeReasons(t, home)
	if !slices.Contains(reasons, telemetry.StoreReasonNoSession) || slices.ContainsFunc(reasons, func(r string) bool { return r != telemetry.StoreReasonNoSession }) {
		t.Errorf("reasons %q", reasons)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"live":"none"`) || strings.Contains(tel, `"live":"record"`) || strings.Contains(tel, `"live":"call"`) {
		t.Errorf("telemetry:\n%s", tel)
	}
}

// A call naming a valid session no hook record holds (hooks not trusted
// yet) still files under that session — its shows, its pause — as
// Codex's ruling (0104 D4); the project is the server's start one, the
// session workspace Vibe starts the server in (C15 §5).
func TestAVibeCallWithoutAHookRecordKeepsItsOwnSession(t *testing.T) {
	home := codexHome(t, nil)
	cs := vibeMCP(t, home)
	showIn(t, home, vibeChatA, creditA)
	memories[creditA] = `{"id":"` + creditA + `","text":"A's fact.","type":"observation","tags":["project:billing"]}`
	if out, isErr := callVibe(t, cs, vibeChatA, "memory_credit", map[string]any{"ids": []string{"aaaaaaaa"}}); isErr || !strings.HasPrefix(out, instructions.CreditLinePrefix) {
		t.Errorf("credit: %v %s", isErr, out)
	}
	// Another session's pause does not stop it: the server knows its session.
	_ = sessions(home).Update(vibeChatB, func(st *session.State) error { st.SetPaused(true, time.Now()); return nil })
	retainStatus.Store(http.StatusServiceUnavailable)
	text := "Decision (2026-11-11): the unrecorded session keeps Redis 7."
	if out, isErr := callVibe(t, cs, vibeChatA, "memory_store", map[string]any{"kind": "decision", "text": text}); isErr {
		t.Fatalf("store: %s", out)
	}
	if n := queuedNote(t, home, text); n.Session != vibeChatA || n.Project != "billing" {
		t.Errorf("note under %q/%q", n.Session, n.Project)
	}
	if !strings.Contains(telemetryText(t, home), `"live":"unrecorded"`) {
		t.Errorf("telemetry:\n%s", telemetryText(t, home))
	}
	// Its own pause: refused.
	_ = sessions(home).Update(vibeChatA, func(st *session.State) error { st.SetPaused(true, time.Now()); return nil })
	if out, isErr := callVibe(t, cs, vibeChatA, "memory_store", map[string]any{"kind": "decision", "text": "Decision (2026-11-11): paused."}); !isErr || !strings.Contains(out, "paused for this session") {
		t.Errorf("paused: %v %s", isErr, out)
	}
}

// The served tools/list declares the hook-injected argument in each
// tool's schema — an optional string, so the runtime's strict
// re-validation of hook rewrites accepts it (0104 D4) — and carries the
// approval hints every harness gets (the recorded list).
func TestServedToolsDeclareTheInjectedSession(t *testing.T) {
	home := codexHome(t, nil)
	cs := vibeMCP(t, home)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 4 {
		t.Fatalf("%d tools served", len(tools.Tools))
	}
	for _, tl := range tools.Tools {
		raw, _ := json.Marshal(tl.InputSchema)
		var schema struct {
			Properties map[string]map[string]any `json:"properties"`
			Required   []string                  `json:"required"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("%s: %v", tl.Name, err)
		}
		p, ok := schema.Properties[harness.VibeCallSessionArg]
		if !ok {
			t.Errorf("%s: no %s property: %s", tl.Name, harness.VibeCallSessionArg, raw)
			continue
		}
		if p["type"] != "string" {
			t.Errorf("%s: %s is a %v", tl.Name, harness.VibeCallSessionArg, p["type"])
		}
		if slices.Contains(schema.Required, harness.VibeCallSessionArg) {
			t.Errorf("%s: %s is required", tl.Name, harness.VibeCallSessionArg)
		}
	}
	// The approval hints are the recorded ones, as every harness's server
	// serves them.
	vibe := toolAnnotations(t, cs)
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "codex", "0.167.0", "checks", "4-approvals-with-hints", "tools-list-annotations.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded []struct {
		Name        string
		Annotations map[string]any
	}
	if err := json.Unmarshal(raw, &recorded); err != nil || len(recorded) != 4 {
		t.Fatalf("%v %d", err, len(recorded))
	}
	for _, r := range recorded {
		for k, v := range r.Annotations {
			if got, ok := vibe[r.Name][k]; !ok || got != v {
				t.Errorf("%s: %s = %v (set %v), recorded %v", r.Name, k, got, ok, v)
			}
		}
	}
}

// The pre_tool injector (0104 D4): a memory call's arguments gain the
// payload's own session id, overwriting a model-supplied value; a call
// that is not a memory tool's, whose arguments are not an object, or
// that another harness makes is left alone — the server fails closed on
// the absent field.
func TestVibePreToolInjectsTheSession(t *testing.T) {
	home := hookHome(t)
	payload := map[string]any{
		"session_id":        vibeRoot,
		"parent_session_id": nil,
		"cwd":               filepath.Join(home, "billing"),
		"hook_event_name":   "pre_tool",
		"tool_name":         "mcp_backsight.memory_search",
		"tool_call_id":      "typescript:3:call_fake_ts:0:tool:0",
		"tool_input":        map[string]any{"queries": []any{"billing"}, harness.VibeCallSessionArg: "model-supplied"},
	}
	out := vibeFire(t, harness.EventPreToolUse, payload)
	var answer struct {
		HookSpecificOutput struct {
			ToolInput map[string]any `json:"tool_input"`
		} `json:"hook_specific_output"`
	}
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatalf("the injector's answer: %v (%s)", err, out)
	}
	got := answer.HookSpecificOutput.ToolInput
	if got[harness.VibeCallSessionArg] != vibeRoot {
		t.Errorf("a model-supplied value was not overwritten: %s", out)
	}
	if !reflect.DeepEqual(got["queries"], []any{"billing"}) {
		t.Errorf("the call's own arguments were dropped: %s", out)
	}
	// Not a memory tool: no answer.
	payload["tool_name"] = "read_file"
	if out := vibeFire(t, harness.EventPreToolUse, payload); out != nil {
		t.Errorf("a non-memory tool got an injection: %s", out)
	}
	// Arguments that are not an object, or absent: no answer.
	payload["tool_name"] = "mcp_backsight.memory_search"
	for _, input := range []any{"not an object", []any{1}, nil} {
		payload["tool_input"] = input
		if out := vibeFire(t, harness.EventPreToolUse, payload); out != nil {
			t.Errorf("tool_input %v got an injection: %s", input, out)
		}
	}
	// The round-trip preserves numbers byte-exact (UseNumber): an integer
	// past 2^53 is not rounded into another value.
	payload["tool_input"] = map[string]any{"big": json.Number("9007199254740993")}
	out = vibeFire(t, harness.EventPreToolUse, payload)
	if !strings.Contains(string(out), "9007199254740993") {
		t.Errorf("a large integer was altered by the round-trip: %s", out)
	}
	// Another harness injects nothing: it names the call's session itself
	// (Codex's _meta, Claude Code's environment).
	raw, _ := json.Marshal(map[string]any{"conversation": "fk1", "folder": filepath.Join(home, "billing"),
		"tool": "mcp_backsight.memory_search", "toolArgs": map[string]any{"queries": []string{"x"}}})
	out, err := handleHook(harness.WithAdapter(context.Background(), mutedTool{}), harness.EventPreToolUse, raw)
	if err != nil {
		t.Fatal(err)
	}
	if out != nil {
		t.Errorf("another harness got an injection: %s", out)
	}
}
