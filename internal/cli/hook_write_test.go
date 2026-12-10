package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hook"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/testtool"
)

type gateOut struct {
	Specific struct {
		Event    string `json:"hookEventName"`
		Decision string `json:"permissionDecision"`
		Reason   string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

func gate(t *testing.T, home string) gateOut {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"session_id": "s1", "cwd": filepath.Join(home, "billing"), "tool_name": "AskUserQuestion",
		"tool_input": map[string]any{"questions": []map[string]any{{"question": "Which PostgreSQL version should billing use?"}}}})
	out, err := handleHook(context.Background(), "pre-tool-use", raw)
	if err != nil {
		t.Fatal(err)
	}
	var g gateOut
	if len(out) > 0 {
		_ = json.Unmarshal(out, &g)
	}
	return g
}

// A refused question carries the reason alone: the memories it used to
// attach were all returned by the search it asks for (issue 400), so it
// recalls nothing, shows nothing and journals no show.
func TestGateDeniesOncePerPromptWithTheReasonAlone(t *testing.T) {
	home := hookHome(t)
	recallAnswer = `[{"id":"0b4c2a52-0000-4000-8000-000000000001","text":"Billing keeps PostgreSQL 16 for partial indexes.","type":"observation","tags":["project:billing"],"scores":{"reranker":0.8}}]`
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts = 2; return nil })
	if err := feedback.SetTurn(pathsOf(home).FeedbackDir(), "s1", feedback.Turn{ID: "t-2", N: 2}); err != nil {
		t.Fatal(err)
	}
	g := gate(t, home)
	if g.Specific.Event != "PreToolUse" || g.Specific.Decision != "deny" || g.Specific.Reason != instructions.GateReason {
		t.Fatalf("%+v", g)
	}
	if len(recallQueries) != 0 {
		t.Errorf("the refusal recalled %q", recallQueries)
	}
	if shows := eventsOf(journalEvents(t, home), "shows"); len(shows) != 0 {
		t.Errorf("the refusal journaled shows %+v", shows)
	}
	if st, _ := sessions(home).Load("s1"); len(st.ShownTexts) != 0 {
		t.Errorf("the refusal kept shown texts %v", st.ShownTexts)
	}
	if g := gate(t, home); g.Specific.Decision != "" {
		t.Errorf("denied twice in one prompt: %+v", g)
	}
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts = 3; return nil })
	if g := gate(t, home); g.Specific.Decision != "deny" {
		t.Error("a new prompt must gate again")
	}
	if !strings.Contains(telemetryText(t, home), `"event":"gate"`) {
		t.Error("gate not logged")
	}
}

func TestGateAllowsAfterAMemorySearch(t *testing.T) {
	home := hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts = 2; st.SearchedPromptID = 2; return nil })
	if g := gate(t, home); g.Specific.Decision != "" {
		t.Errorf("%+v", g)
	}
}

// memorySearched fires the PostToolUse of a memory_search in session s1,
// the subagent's when agent is set.
func memorySearched(t *testing.T, agent string) {
	t.Helper()
	in := map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": []map[string]string{{"type": "text", "text": "No memories found."}}}
	if agent != "" {
		in["agent_id"] = agent
	}
	fire(t, "post-tool-use", in)
}

// A message the user queues while Claude works raises the prompt count,
// not the turn: the search made before it still lets the question through
// (it was refused a second time), until the turn ends at Stop.
func TestGateAllowsAQuestionAfterASearchAndAQueuedMessage(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", longPrompt)
	if g := gate(t, home); g.Specific.Decision != "deny" {
		t.Fatalf("a question before any search: %+v", g)
	}
	memorySearched(t, "")
	prompt(t, home, "s1", "and check the staging database too") // queued during the turn
	if g := gate(t, home); g.Specific.Decision != "" {
		t.Errorf("the question after the search was refused again: %+v", g)
	}
	fire(t, "stop", map[string]any{"session_id": "s1", "cwd": home, "last_assistant_message": "Which database?"})
	prompt(t, home, "s1", longPrompt)
	if g := gate(t, home); g.Specific.Decision != "deny" {
		t.Errorf("a new turn that searched nothing was let through: %+v", g)
	}
}

// A Stop while the session is paused still ends the turn: the next turn
// searches again before a question.
func TestGateTurnEndsAtAPausedStop(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", longPrompt)
	memorySearched(t, "")
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Paused = true; return nil })
	fire(t, "stop", map[string]any{"session_id": "s1", "cwd": home, "last_assistant_message": "Done."})
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Paused = false; return nil })
	prompt(t, home, "s1", longPrompt)
	if g := gate(t, home); g.Specific.Decision != "deny" {
		t.Errorf("the search of a turn that ended paused let the next turn's question through: %+v", g)
	}
}

// A Stop the end-of-turn check blocks does not end the turn: Claude goes
// on in it, so its search still lets a question through after a queued
// message.
func TestGateTurnGoesOnAfterABlockedStop(t *testing.T) {
	home := hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error {
		st.Prompts, st.GatedPrompt, st.SearchedPromptID, st.TurnSearched = 3, 2, 2, true
		return nil
	})
	j := showTurn(t, home, "s1", "t-3", 3, false)
	journalShow(t, j, "t-3", "", "search", stopIDA) // shown, never declared
	if decision, _, _ := stopHook(t, "stop", map[string]any{"session_id": "s1", "cwd": home, "last_assistant_message": "Searching."}); decision != "block" {
		t.Fatalf("the stop check did not block: %q", decision)
	}
	if g := gate(t, home); g.Specific.Decision != "" {
		t.Errorf("a question after a blocked Stop was refused: %+v", g)
	}
}

// A session starting cannot be mid-turn: a search flag left by a process
// that ended without a Stop is dropped.
func TestSessionStartupEndsTheLastTurn(t *testing.T) {
	home := hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error {
		st.Prompts, st.SearchedPromptID, st.TurnSearched = 2, 2, true
		return nil
	})
	fire(t, "session-start", map[string]any{"session_id": "s1", "source": "startup", "cwd": filepath.Join(home, "billing")})
	if st, _ := sessions(home).Load("s1"); st.TurnSearched {
		t.Error("startup kept the last process's search flag")
	}
	_ = sessions(home).Update("s1", func(st *session.State) error { st.TurnSearched = true; return nil })
	fire(t, "session-start", map[string]any{"session_id": "s1", "source": "compact", "cwd": filepath.Join(home, "billing")})
	if st, _ := sessions(home).Load("s1"); !st.TurnSearched {
		t.Error("a compaction, mid-turn, dropped the search flag")
	}
}

// A subagent's search is not the main agent's: a queued message after it
// leaves the question refused.
func TestGateIgnoresASubagentsSearchAcrossAQueuedMessage(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", longPrompt)
	memorySearched(t, "agent-7")
	prompt(t, home, "s1", "and check the staging database too")
	if g := gate(t, home); g.Specific.Decision != "deny" {
		t.Errorf("a subagent's search let the question through: %+v", g)
	}
}

func TestStopRecordsTheLastReply(t *testing.T) {
	home := hookHome(t)
	if h := fire(t, "stop", map[string]any{"session_id": "s1", "cwd": home, "last_assistant_message": strings.Repeat("a", 5000) + " Shall I merge?"}); h.Specific.Context != "" || h.SystemMessage != "" {
		t.Errorf("stop must print nothing: %+v", h)
	}
	st, _ := sessions(home).Load("s1")
	if !strings.HasSuffix(st.LastAssistant, "Shall I merge?") || len([]rune(st.LastAssistant)) > 1000 {
		t.Errorf("%d chars: ...%s", len(st.LastAssistant), st.LastAssistant[max(0, len(st.LastAssistant)-20):])
	}
}

// subagentTranscript writes the transcript a real subagent leaves next to
// its session's and returns the session transcript's path.
func subagentTranscript(t *testing.T, sid, agentID string) string {
	t.Helper()
	dir := t.TempDir()
	parent := filepath.Join(dir, sid+".jsonl")
	_ = os.WriteFile(parent, []byte(`{"type":"user","uuid":"u1","sessionId":"`+sid+`","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"go"}}`+"\n"), 0o600)
	sub := filepath.Join(dir, sid, "subagents")
	_ = os.MkdirAll(sub, 0o700)
	_ = os.WriteFile(filepath.Join(sub, "agent-"+agentID+".jsonl"), []byte(`{"type":"assistant"}`+"\n"), 0o600)
	return parent
}

func TestSubagentStopQueuesItsReport(t *testing.T) {
	home := hookHome(t)
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "agent-7", "agent_type": "Explore", "cwd": filepath.Join(home, "billing"),
		"transcript_path":        subagentTranscript(t, "s1", "agent-7"),
		"last_assistant_message": "Found the leak in pool.go. Token ghp_" + strings.Repeat("a1B2c3D4e5F6", 3) + " was in the log. " + strings.Repeat("x", 5000)})
	raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl"))
	if !strings.Contains(string(raw), `"document_id":"subagent:s1:agent-7"`) || !strings.Contains(string(raw), `"source":"subagent"`) ||
		!strings.Contains(string(raw), `"agent_type":"Explore"`) ||
		strings.Contains(string(raw), "a1B2c3D4e5F6a1B2") || !strings.Contains(string(raw), "pool.go") {
		t.Fatalf("outbox:\n%.600s", raw)
	}
	var n struct {
		Content string `json:"content"`
	}
	_ = json.Unmarshal([]byte(strings.SplitN(string(raw), "\n", 2)[0]), &n)
	if len([]rune(n.Content)) > 4000 {
		t.Errorf("report %d chars", len([]rune(n.Content)))
	}
	if st, _ := sessions(home).Load("s1"); !st.SubagentDone {
		t.Error("subagent result not recorded for the approval detector")
	}
}

func TestSubagentStopHonoursPauseAndTheWriteFlag(t *testing.T) {
	home := hookHome(t)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Paused = true; return nil })
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "a", "cwd": filepath.Join(home, "billing"), "transcript_path": subagentTranscript(t, "s1", "a"), "last_assistant_message": padTo("report", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); len(raw) != 0 {
		t.Error("paused session queued a report")
	}
	cfg := filepath.Join(home, "backsight", "config", "config.toml")
	raw, _ := os.ReadFile(cfg)
	_ = os.WriteFile(cfg, append(raw, []byte("[components]\nwrite = false\n")...), 0o600)
	fire(t, "subagent-stop", map[string]any{"session_id": "s2", "agent_id": "a", "cwd": filepath.Join(home, "billing"), "transcript_path": subagentTranscript(t, "s2", "a"), "last_assistant_message": padTo("report", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); len(raw) != 0 {
		t.Error("write = false queued a report")
	}
}

func TestSessionEndSpawnsADetachedFlush(t *testing.T) {
	home := hookHome(t)
	var got []string
	old := spawnDetached
	spawnDetached = func(args ...string) error { got = args; return nil }
	t.Cleanup(func() { spawnDetached = old })
	fire(t, "session-end", map[string]any{"session_id": "s1", "cwd": home, "reason": "prompt_input_exit"})
	if strings.Join(got, " ") != "retain flush --session s1" {
		t.Errorf("spawned %v", got)
	}
	got = nil
	fire(t, "session-end", map[string]any{"session_id": "../x", "cwd": home})
	if got != nil {
		t.Errorf("an invalid session id was passed on: %v", got)
	}
}

func TestSubagentStopSkipsTheReportOfAHeadlessSession(t *testing.T) {
	home := hookHome(t)
	parent := subagentTranscript(t, "s1", "a") // a real subagent, of a headless session
	_ = os.WriteFile(parent, []byte(`{"type":"user","uuid":"u1","sessionId":"s1","cwd":"/w","entrypoint":"sdk-cli","message":{"role":"user","content":"cron digest"}}`+"\n"), 0o600)
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "a", "cwd": filepath.Join(home, "billing"),
		"transcript_path": parent, "last_assistant_message": padTo("All 11 workers exited with code 0.", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); len(raw) != 0 {
		t.Fatalf("a headless session's subagent report was queued:\n%s", raw)
	}
	interactive := subagentTranscript(t, "s2", "a")
	fire(t, "subagent-stop", map[string]any{"session_id": "s2", "agent_id": "a", "cwd": filepath.Join(home, "billing"),
		"transcript_path": interactive, "last_assistant_message": padTo("Found the leak in pool.go.", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); !strings.Contains(string(raw), "pool.go") {
		t.Errorf("an interactive session's report was not queued:\n%s", raw)
	}
}

func TestSubagentStopIgnoresInternalHelperAgents(t *testing.T) {
	home := hookHome(t)
	parent := filepath.Join(t.TempDir(), "s1.jsonl") // the session's transcript, no subagents/ file for this agent
	_ = os.WriteFile(parent, []byte(`{"type":"user","uuid":"u1","sessionId":"s1","cwd":"/w","entrypoint":"cli","message":{"role":"user","content":"go"}}`+"\n"), 0o600)
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "a1fc250e6b154ac35", "cwd": filepath.Join(home, "billing"),
		"transcript_path": parent, "last_assistant_message": padTo("Reviewing checkMention in docs_commands_test.go", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); len(raw) != 0 {
		t.Fatalf("a helper agent's status line was queued:\n%s", raw)
	}
	if st, _ := sessions(home).Load("s1"); st.SubagentDone {
		t.Error("a helper agent counted as a subagent result for the approval detector")
	}
	// agent_transcript_path, when Claude Code gives it, is the one checked.
	real := subagentTranscript(t, "s3", "b")
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "x", "cwd": filepath.Join(home, "billing"),
		"agent_transcript_path": filepath.Join(strings.TrimSuffix(real, ".jsonl"), "subagents", "agent-b.jsonl"), "last_assistant_message": padTo("Found the leak in pool.go.", 450)})
	if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); !strings.Contains(string(raw), "pool.go") {
		t.Errorf("a subagent with agent_transcript_path was not queued:\n%s", raw)
	}
}

// gitRepo makes dir a git repository with origin remote.
func gitRepo(t *testing.T, dir, remote string) {
	t.Helper()
	testtool.RequireGit(t)
	_ = os.MkdirAll(dir, 0o700)
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

// A subagent's report goes to the own repository its work was in, and
// the hook records the decision; a third-party clone's work stays with
// the session's project.
func TestSubagentStopFilesTheReportWhereItsWorkIs(t *testing.T) {
	home := hookHome(t)
	billing, shop, vendor := filepath.Join(home, "billing"), filepath.Join(home, "src", "shop"), filepath.Join(home, "build", "vendor-tool")
	gitRepo(t, billing, "git@github.com:me/billing.git")
	gitRepo(t, shop, "git@github.com:me/shop.git")
	gitRepo(t, vendor, "https://github.com/someone/vendor-tool")
	// s3's transcript lags: its final reply is not written yet, so its
	// evidence may be partial and the report keeps its session's project.
	for _, c := range []struct{ sid, edits, want string }{{"s1", shop, "shop"}, {"s2", vendor, "billing"}, {"s3", shop, "billing"}} {
		parent := subagentTranscript(t, c.sid, "ag1")
		_ = os.WriteFile(parent, []byte(`{"type":"user","uuid":"u1","sessionId":"`+c.sid+`","cwd":"`+testtool.JSONPath(billing)+`","entrypoint":"cli","message":{"role":"user","content":"go"}}`+"\n"), 0o600)
		agent := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-ag1.jsonl")
		line := func(uuid, file string) string {
			return `{"type":"assistant","isSidechain":true,"uuid":"` + uuid + `","cwd":"` + testtool.JSONPath(billing) + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + uuid + `","name":"Edit","input":{"file_path":"` + testtool.JSONPath(filepath.Join(file, "x.go")) + `"}}]}}` + "\n"
		}
		reply := `{"type":"assistant","isSidechain":true,"uuid":"r","cwd":"` + testtool.JSONPath(billing) + `","message":{"role":"assistant","content":[{"type":"text","text":"` + padTo("Fixed in "+c.sid, 450) + `"}]}}` + "\n"
		if c.sid == "s3" {
			reply = ""
		}
		_ = os.WriteFile(agent, []byte(`{"type":"user","isSidechain":true,"uuid":"p","cwd":"`+testtool.JSONPath(billing)+`","message":{"role":"user","content":"Fix it."}}`+"\n"+line("e1", c.edits)+line("e2", c.edits)+reply), 0o600)
		fire(t, "subagent-stop", map[string]any{"session_id": c.sid, "agent_id": "ag1", "agent_type": "general-purpose", "cwd": billing,
			"transcript_path": parent, "last_assistant_message": padTo("Fixed in "+c.sid, 450)})
	}
	raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl"))
	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var n struct {
			DocumentID string `json:"document_id"`
			Project    string `json:"project"`
		}
		_ = json.Unmarshal([]byte(l), &n)
		got[n.DocumentID] = n.Project
	}
	if got["subagent:s1:ag1"] != "shop" || got["subagent:s2:ag1"] != "billing" || got["subagent:s3:ag1"] != "billing" {
		t.Errorf("report projects %v", got)
	}
	// the decision travels with the report, into its document's metadata
	if !strings.Contains(string(raw), `"attribution":"evidence"`) || !strings.Contains(string(raw), `"attribution":"incomplete"`) {
		t.Errorf("outbox without the decisions:\n%s", raw)
	}
	tel := telemetryText(t, home)
	if !strings.Contains(tel, `"event":"attribution"`) || !strings.Contains(tel, `"path_rule":"shop"`) || !strings.Contains(tel, `"base":"billing"`) {
		t.Errorf("the decision was not recorded:\n%s", tel)
	}
}

// A SubagentStop that started late (a spawn slowed by a scan, a loaded
// disk) has its kill close: the path rule's 1.5 s budget is cut to the
// time left before the lock deadline (the kill less
// subagentAppendMargin), so the append still comes before the kill. Past
// that deadline the rule resolves nothing: the report keeps its session's
// project, provisional ("timeout"), and is queued.
func TestSubagentStopBoundsItsAttributionByTheKill(t *testing.T) {
	home := hookHome(t)
	billing, shop := filepath.Join(home, "billing"), filepath.Join(home, "src", "shop")
	gitRepo(t, billing, "git@github.com:me/billing.git")
	gitRepo(t, shop, "git@github.com:me/shop.git")
	parent := subagentTranscript(t, "s1", "ag1")
	_ = os.WriteFile(parent, []byte(`{"type":"user","uuid":"u1","sessionId":"s1","cwd":"`+testtool.JSONPath(billing)+`","entrypoint":"cli","message":{"role":"user","content":"go"}}`+"\n"), 0o600)
	agent := filepath.Join(strings.TrimSuffix(parent, ".jsonl"), "subagents", "agent-ag1.jsonl")
	edit := func(uuid string) string {
		return `{"type":"assistant","isSidechain":true,"uuid":"` + uuid + `","cwd":"` + testtool.JSONPath(billing) + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + uuid + `","name":"Edit","input":{"file_path":"` + testtool.JSONPath(filepath.Join(shop, "x.go")) + `"}}]}}` + "\n"
	}
	reply := `{"type":"assistant","isSidechain":true,"uuid":"r","cwd":"` + testtool.JSONPath(billing) + `","message":{"role":"assistant","content":[{"type":"text","text":"Fixed it"}]}}` + "\n"
	_ = os.WriteFile(agent, []byte(`{"type":"user","isSidechain":true,"uuid":"p","cwd":"`+testtool.JSONPath(billing)+`","message":{"role":"user","content":"Fix it."}}`+"\n"+edit("e1")+edit("e2")+reply), 0o600)
	// The kill is due within the append margin: the lock deadline passed.
	t.Setenv(hook.KillAtEnv, strconv.FormatInt(time.Now().Add(subagentAppendMargin-time.Millisecond).UnixNano(), 10))
	fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "ag1", "agent_type": "general-purpose", "cwd": billing,
		"transcript_path": parent, "last_assistant_message": padTo("Fixed it", 450)})
	raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl"))
	var n struct {
		DocumentID  string `json:"document_id"`
		Project     string `json:"project"`
		Attribution string `json:"attribution"`
	}
	_ = json.Unmarshal(raw, &n)
	if n.DocumentID != "subagent:s1:ag1" || n.Project != "billing" || n.Attribution != "timeout" {
		t.Errorf("queued %+v (outbox %q), want the report under its session's project, its attribution timed out", n, raw)
	}
}

// SubagentStop's child is killed at hook.KillAt: the time its supervisor
// passed, else its own start plus hook.ChildDeadline. Its append is handed
// the kill time less subagentAppendMargin as the outbox's lock deadline
// (the outbox's tests show a wait gives up there); with the lock held by
// someone else the whole time, the append is refused (a "failed" retain
// event), never queued.
func TestSubagentStopGivesUpTheLockBeforeTheChildDeadline(t *testing.T) {
	for _, c := range []struct {
		name   string
		passed time.Duration // the kill time the supervisor passed, after the child's start; 0: none
	}{
		{"its own clock", 0},
		// The spawn took 1.8 s of the 3 s (a fresh exe Defender scans):
		// the child's own clock would wait 1.8 s past its kill.
		{"the supervisor's kill time", 1200 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := hookHome(t)
			l, err := state.TryAcquire(retain.NotesOutbox(pathsOf(home)).LockPath, "test holder")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Release() }()
			start := time.Now()
			old, oldAppend := hookChildStart, appendSubagentNote
			hookChildStart = start
			var handed []time.Time
			appendSubagentNote = func(ob retain.Outbox, n retain.Note) (bool, error) {
				handed = append(handed, ob.LockDeadline)
				return oldAppend(ob, n)
			}
			t.Cleanup(func() { hookChildStart, appendSubagentNote = old, oldAppend })
			killAt := start.Add(hook.ChildDeadline("subagent-stop", nil))
			t.Setenv(hook.KillAtEnv, "")
			if c.passed > 0 {
				killAt = start.Add(c.passed)
				t.Setenv(hook.KillAtEnv, strconv.FormatInt(killAt.UnixNano(), 10))
			}
			fire(t, "subagent-stop", map[string]any{"session_id": "s1", "agent_id": "a", "cwd": filepath.Join(home, "billing"),
				"transcript_path": subagentTranscript(t, "s1", "a"), "last_assistant_message": padTo("report", 450)})
			if want := killAt.Add(-subagentAppendMargin); len(handed) != 1 || !handed[0].Equal(want) {
				t.Errorf("lock deadlines handed %v, want one at the kill less the margin (%v after the start)", handed, want.Sub(start))
			}
			if raw, _ := os.ReadFile(filepath.Join(pathsOf(home).OutboxDir(), "notes.jsonl")); len(raw) != 0 {
				t.Errorf("queued under a held lock:\n%s", raw)
			}
			if tel := telemetryText(t, home); !strings.Contains(tel, `"event":"retain"`) || !strings.Contains(tel, `"status":"failed"`) {
				t.Errorf("no failed retain event:\n%s", tel)
			}
		})
	}
}
