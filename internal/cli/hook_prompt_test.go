package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/session"
)

const longPrompt = "Which PostgreSQL version does the billing service run, and why did we pick it last month?"

func hits(scores ...float64) string {
	var items []string
	for i, sc := range scores {
		id := "m" + itoa(i+1)
		items = append(items, `{"id":"`+id+`","text":"memory `+id+` about billing","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":`+strconv.FormatFloat(sc, 'f', -1, 64)+`}}`)
	}
	return "[" + strings.Join(items, ",") + "]"
}

func prompt(t *testing.T, home, sid, text string) hookOut {
	t.Helper()
	return fire(t, "user-prompt-submit", map[string]any{"session_id": sid, "prompt": text, "cwd": filepath.Join(home, "billing")})
}

func telemetryText(t *testing.T, home string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(pathsOf(home).TelemetryDir(), "*.jsonl"))
	var all string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		all += string(b)
	}
	return all
}

func TestFirstPromptRecallsAndReminds(t *testing.T) {
	home := hookHome(t)
	recallAnswer = `[{"id":"m1","text":"Billing keeps PostgreSQL 16 for partial indexes.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.8}},
		{"id":"m2","text":"Billing moved to Postgres 16 in October.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.7}},
		{"id":"m3","text":"` + strings.Repeat("long text ", 60) + `","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.6}},
		{"id":"m4","text":"a fourth","type":"observation","tags":["project:billing"],"scores":{"reranker":0.55}},
		{"id":"weak","text":"weak","type":"observation","tags":["project:billing"],"scores":{"reranker":0.46}}]`
	h := prompt(t, home, "s1", longPrompt+"\n```go\nfunc secretCode() {}\n```")
	c := h.Specific.Context
	if h.Specific.Event != "UserPromptSubmit" || !strings.Contains(c, instructions.RecallHeader) || !strings.Contains(c, "PostgreSQL 16 for partial") ||
		strings.Contains(c, "a fourth") || strings.Contains(c, "weak") || !strings.Contains(c, instructions.Reminder) {
		t.Fatalf("context:\n%s", c)
	}
	block, _, _ := strings.Cut(c, instructions.Reminder)
	block = strings.TrimSuffix(strings.TrimSpace(block), instructions.CreditAsk)
	// + each memory's date, its mention mark included (issue 393: about
	// 12 characters more each, 22 with the mark)
	if n := len([]rune(block)); n > 800+len([]rune(instructions.RecallHeader))+10+3*22 {
		t.Errorf("recall block %d chars:\n%s", n, block)
	}
	for _, q := range recallQueries {
		if strings.Contains(q, "secretCode") || len([]rune(q)) > 300 {
			t.Errorf("query keeps code or is too long: %q", q)
		}
	}
	st, _ := sessions(home).Load("s1")
	if st.Prompts != 1 || st.LastInject != 1 || len(st.Injected) == 0 || st.Injected[0].Rule != "first" || st.CharsInjected == 0 {
		t.Errorf("state %+v", st)
	}
	if tel := telemetryText(t, home); !strings.Contains(tel, `"event":"prompt"`) || !strings.Contains(tel, `"decision":"recall"`) {
		t.Errorf("telemetry:\n%s", tel)
	}
	if len(recallMaxTokens) == 0 || slices.ContainsFunc(recallMaxTokens, func(m int) bool { return m != 1500 }) {
		t.Errorf("prompt recall must keep 1500 tokens a call, sent %v", recallMaxTokens)
	}
}

func TestMachineMessagesAreSkipped(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	for _, msg := range []string{"<task-notification><task-id>x</task-id></task-notification>", "<system-reminder>auto</system-reminder> hello there",
		"Another Claude session sent a message: hi", "<local-command-stdout>ok</local-command-stdout>"} {
		if h := prompt(t, home, "s1", msg); h.Specific.Context != "" {
			t.Errorf("%q got %q", msg, h.Specific.Context)
		}
	}
	if st, _ := sessions(home).Load("s1"); st.Prompts != 0 {
		t.Errorf("machine messages counted as prompts: %d", st.Prompts)
	}
	if !strings.Contains(telemetryText(t, home), `"reason":"machine"`) {
		t.Error("no machine skip in telemetry")
	}
}

func TestRecallRulesGapTopicShiftSeenAndShortPrompts(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9, 0.85)
	prompt(t, home, "s1", longPrompt) // first: injects m1, m2
	recallAnswer = hits(0.9, 0.85, 0.8)
	if h := prompt(t, home, "s1", longPrompt+" Please also check the billing PostgreSQL indexes."); strings.Contains(h.Specific.Context, instructions.RecallHeader) {
		t.Errorf("same topic within the gap recalled:\n%s", h.Specific.Context)
	}
	if h := prompt(t, home, "s1", "ok"); strings.Contains(h.Specific.Context, instructions.RecallHeader) {
		t.Error("a short prompt recalled")
	}
	h := prompt(t, home, "s1", longPrompt+" One more time, the PostgreSQL version of the billing service?") // 4th: gap reached
	if !strings.Contains(h.Specific.Context, "memory m3") || strings.Contains(h.Specific.Context, "memory m1 ") {
		t.Errorf("gap recall must skip memories already seen:\n%s", h.Specific.Context)
	}
	recallAnswer = `[{"id":"k1","text":"Kubernetes ingress uses Traefik with Let's Encrypt.","type":"observation","tags":["project:billing"],"scores":{"reranker":0.9}}]`
	h = prompt(t, home, "s1", "Completely different subject: how is the kubernetes ingress controller configured with traefik certificates?")
	if !strings.Contains(h.Specific.Context, "Traefik") {
		t.Errorf("a topic shift must recall:\n%s", h.Specific.Context)
	}
	st, _ := sessions(home).Load("s1")
	if st.Injected[len(st.Injected)-1].Rule != "topic_shift" {
		t.Errorf("rule %q", st.Injected[len(st.Injected)-1].Rule)
	}
}

func TestStickyMemoriesAreMutedAcrossSessions(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	for _, sid := range []string{"a", "b", "c"} {
		if h := prompt(t, home, sid, longPrompt); !strings.Contains(h.Specific.Context, "memory m1") {
			t.Fatalf("session %s: not injected", sid)
		}
	}
	if h := prompt(t, home, "d", longPrompt); strings.Contains(h.Specific.Context, "memory m1") {
		t.Error("a 4th injection within 24 h was not muted")
	}
	recallAnswer = hits(0.98)
	if h := prompt(t, home, "e", longPrompt); !strings.Contains(h.Specific.Context, "memory m1") {
		t.Error("a very strong match must bypass the mute")
	}
}

func TestContextBudgetStopsInjections(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.CharsInjected = 6000; st.Prompts = 5; st.LastInject = 1; return nil })
	if h := prompt(t, home, "s1", longPrompt); strings.Contains(h.Specific.Context, instructions.RecallHeader) {
		t.Error("injected past the session budget")
	}
	if !strings.Contains(telemetryText(t, home), `"reason":"budget"`) {
		t.Error("budget skip not logged")
	}
}

func TestNudgeNamesTermsThePromptMentions(t *testing.T) {
	home := hookHome(t)
	idx := recall.Index{BuiltAt: time.Now(), Names: map[string][]recall.ProjectCount{
		"PostgreSQL": {{Project: "billing", Count: 4}}, "pgbouncer": {{Project: "infra", Count: 2}}, "Grafana": {{Project: "garage", Count: 1}}}}
	_ = idx.Save(pathsOf(home).EntitiesFile())
	recallAnswer = "[]"
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Prompts, st.LastInject = 3, 1; return nil })
	quiet := "Tune the PostgreSQL pool behind pgbouncer for the nightly batch jobs please" // two known names, >= 40 chars
	h := prompt(t, home, "s1", quiet)                                                      // prompt 4: three quiet prompts before it
	if !strings.Contains(h.Specific.Context, "No memory search for a few prompts") || !strings.Contains(h.Specific.Context, "PostgreSQL") || !strings.Contains(h.Specific.Context, "pgbouncer") {
		t.Fatalf("no nudge:\n%s", h.Specific.Context)
	}
	if h := prompt(t, home, "s1", quiet); strings.Contains(h.Specific.Context, "No memory search") {
		t.Error("nudged again right after a nudge")
	}
	_ = sessions(home).Update("s2", func(st *session.State) error { st.Prompts, st.LastInject = 3, 1; return nil })
	if h := prompt(t, home, "s2", "Only PostgreSQL is mentioned in this long enough prompt here"); strings.Contains(h.Specific.Context, "No memory search") {
		t.Error("nudged with a single known name")
	}
	_ = sessions(home).Update("s3", func(st *session.State) error { st.Prompts, st.LastInject = 3, 1; return nil })
	if h := prompt(t, home, "s3", "PostgreSQL pgbouncer?"); strings.Contains(h.Specific.Context, "No memory search") {
		t.Error("nudged on a short prompt")
	}
	_ = sessions(home).Update("s4", func(st *session.State) error { st.Prompts, st.LastInject, st.SearchedPromptID = 3, 1, 2; return nil })
	if h := prompt(t, home, "s4", quiet); strings.Contains(h.Specific.Context, "No memory search") {
		t.Error("nudged one prompt after a search")
	}
	_ = sessions(home).Update("s5", func(st *session.State) error { st.Prompts, st.LastInject = 3, 1; return nil })
	if h := prompt(t, home, "s5", "Please fix issue https://github.com/o/r/issues/144 for PostgreSQL pgbouncer"); strings.Contains(h.Specific.Context, "No memory search") || !strings.Contains(h.Specific.Context, "issues/144") {
		t.Errorf("a pointer prompt gets the pointer line, not the nudge:\n%s", h.Specific.Context)
	}
}

func TestPostToolUseMarksTheSearchAndSeenIDs(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", longPrompt)
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": []map[string]string{{"type": "text", "text": "[billing]\n- PostgreSQL 16 (2026-10-20, 4d ago, 18ffc1b1-7481-42b0-be72-f487a392d647, 0.80)"}}})
	st, _ := sessions(home).Load("s1")
	if st.SearchedPromptID != 1 || len(st.Seen) != 1 || st.Seen[0] != "18ffc1b1-7481-42b0-be72-f487a392d647" {
		t.Errorf("%+v", st)
	}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_store",
		"tool_response": "stored (decision, project billing) note:3d9d9f67-288e-5799-80be-02f3335bb88c"})
	if st, _ := sessions(home).Load("s1"); len(st.Stored) != 1 || st.Stored[0] != "note:3d9d9f67-288e-5799-80be-02f3335bb88c" {
		t.Errorf("stored %v", st.Stored)
	}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "Bash", "tool_response": "x"})
	if st, _ := sessions(home).Load("s1"); st.SearchedPromptID != 1 {
		t.Error("another tool changed the search flag")
	}
}

func TestDetectorLines(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	if h := prompt(t, home, "s1", "From now on we always use tabs in Makefiles, never spaces."); !strings.Contains(h.Specific.Context, instructions.DetectorRule) {
		t.Errorf("rule:\n%s", h.Specific.Context)
	}
	if h := prompt(t, home, "s1", "à partir de maintenant, on garde PostgreSQL 16"); !strings.Contains(h.Specific.Context, instructions.DetectorRule) {
		t.Errorf("French rule:\n%s", h.Specific.Context)
	}
	if h := prompt(t, home, "s1", "ok go"); strings.Contains(h.Specific.Context, instructions.DetectorApproval) {
		t.Error("approval without a question or subagent result before it")
	}
	_ = sessions(home).Update("s1", func(st *session.State) error { st.LastAssistant = "Shall I merge the PR?"; return nil })
	if h := prompt(t, home, "s1", "ok go"); !strings.Contains(h.Specific.Context, instructions.DetectorApproval) {
		t.Errorf("approval after a question:\n%s", h.Specific.Context)
	}
	if !strings.Contains(telemetryText(t, home), `"detector":"approval"`) {
		t.Error("detector not logged")
	}
}

func TestUnavailableMemoryIsShownOncePerSession(t *testing.T) {
	home := hookHome(t)
	recallStatus.Store(500)
	h := prompt(t, home, "s1", longPrompt)
	if !strings.Contains(h.SystemMessage, "memory unavailable") || h.Specific.Context == "" && h.SystemMessage == "" {
		t.Fatalf("%+v", h)
	}
	if h := prompt(t, home, "s1", longPrompt+" again, a different long question about deployment pipelines"); h.SystemMessage != "" {
		t.Errorf("shown twice: %q", h.SystemMessage)
	}
}

func TestOutcomeOfThePreviousInjection(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	prompt(t, home, "s1", longPrompt)
	_ = sessions(home).Update("s1", func(st *session.State) error {
		st.LastAssistant = "> 🧠 **From memory (billing)** — PostgreSQL 16."
		return nil
	})
	prompt(t, home, "s1", "no, actually we never use PostgreSQL 15 anywhere")
	tel := telemetryText(t, home)
	if !strings.Contains(tel, `"event":"outcome"`) || !strings.Contains(tel, `"credited":"exact"`) || !strings.Contains(tel, `"contradicted":true`) {
		t.Errorf("telemetry:\n%s", tel)
	}
}

// Issue 317: when a machine message (a sub-agent's hand-back, another
// session's message, a skill's expansion) came after the injection, the
// developer's next prompt answers that work, not the memory: the outcome
// is still logged, never as contradicted. The next injection is judged
// again.
func TestOutcomeAfterAMachineMessageIsNotContradicted(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	prompt(t, home, "s1", longPrompt)
	for _, machine := range []string{"<task-notification>\n<task-id>a1</task-id>\n</task-notification>",
		"Another Claude session sent a message:\n<agent-message from=\"a1\">\n[Subagent hand-back] done</agent-message>"} {
		prompt(t, home, "s1", machine)
	}
	prompt(t, home, "s1", "no, actually we never use PostgreSQL 15 anywhere")
	outcomes := func() []string {
		var out []string
		for _, l := range strings.Split(telemetryText(t, home), "\n") {
			if strings.Contains(l, `"event":"outcome"`) {
				out = append(out, l)
			}
		}
		return out
	}
	if o := outcomes(); len(o) != 1 || !strings.Contains(o[0], `"contradicted":false`) || !strings.Contains(o[0], `"n":1`) {
		t.Fatalf("outcomes %q", o)
	}
	// a later injection (prompt 2's) followed by the developer's own
	// correction counts: the machine message came before it
	_ = sessions(home).Update("s1", func(st *session.State) error {
		st.LastInject = st.Prompts
		st.Injected = append(st.Injected, session.Injection{ID: "m2", Prompt: st.Prompts})
		return nil
	})
	prompt(t, home, "s1", "no, actually we never deploy billing on Fridays")
	if o := outcomes(); len(o) != 2 || !strings.Contains(o[1], `"contradicted":true`) {
		t.Errorf("outcomes %q", o)
	}
}

// v7: the prompt-recall block ends with the ask to declare the memories
// used, on the first prompt (before the reminder) as on later ones.
func TestRecallHeaderEndsWithTheCreditLine(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	c := prompt(t, home, "s1", longPrompt).Specific.Context
	block, _, _ := strings.Cut(c, instructions.Reminder)
	if !strings.HasPrefix(block, instructions.RecallHeader+"\n- [billing · mixed · m1] memory m1 about billing") || !strings.HasSuffix(strings.TrimSpace(block), "\n"+instructions.CreditAsk) {
		t.Errorf("first prompt's block:\n%s", c)
	}
	recallAnswer = hits(0, 0.9)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.LastInject = -10; return nil }) // the gap has passed
	c = prompt(t, home, "s1", "Which deployment pipeline does the billing service use for its nightly releases?").Specific.Context
	if !strings.HasPrefix(c, instructions.RecallHeader+"\n- [billing · mixed · m2] memory m2") || !strings.HasSuffix(c, "\n"+instructions.CreditAsk) {
		t.Errorf("later block:\n%s", c)
	}
}

// feedback.enabled off: memory_credit is not offered, and no text the
// agent reads names it (session guide, MCP instructions, reminder, recall
// block, search result); on, each carries the v7 ask but the session guide,
// which sits beside the MCP instructions and leaves it to them (0083 C7).
func TestCreditAskFollowsFeedback(t *testing.T) {
	for _, feedback := range []bool{true, false} {
		home := hookHome(t)
		extra := ""
		if !feedback {
			extra = "\n[feedback]\nenabled = false\n"
			appendConfig(t, home, extra)
		}
		want := instructions.For(feedback)
		recallAnswer = hits(0.9)
		guide := fire(t, "session-start", map[string]any{"session_id": "s1", "source": "startup", "cwd": filepath.Join(home, "billing")}).Specific.Context
		first := prompt(t, home, "s1", longPrompt).Specific.Context
		cs := mcpSessionWith(t, extra) // a home of its own, after the hooks
		recallAnswer = hits(0.9)
		search, _ := call(t, cs, "memory_search", map[string]any{"queries": []string{"postgres version"}})
		texts := map[string]string{"guide": guide, "first prompt": first, "mcp instructions": cs.InitializeResult().Instructions, "search": search}
		for name, text := range texts {
			if strings.Contains(text, "memory_credit") != (feedback && name != "guide") {
				t.Errorf("feedback %v, %s:\n%s", feedback, name, text)
			}
		}
		block, _, _ := strings.Cut(first, want.Reminder)
		if !strings.HasPrefix(guide, want.Guide) || !strings.Contains(first, want.Reminder) || !strings.HasSuffix(strings.TrimSpace(block), "\n"+want.RecallEnd) ||
			cs.InitializeResult().Instructions != want.ShortGuide || !strings.HasSuffix(search, "\n"+want.SearchEnd+"\n") {
			t.Errorf("feedback %v: guide %q\nfirst prompt %q\nsearch %q", feedback, guide, first, search)
		}
	}
}

// outcomes is the outcome events of session sid, in order.
func outcomes(t *testing.T, home, sid string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(telemetryText(t, home), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(l), &e) == nil && e["event"] == "outcome" && e["session"] == sid {
			out = append(out, e)
		}
	}
	return out
}

// An outcome says where its credit came from: a memory_credit call
// journaled in the judged turn (tool), else a citation found in the reply;
// a credit of another session or of a subagent counts for none.
func TestOutcomeCreditSource(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	credit := func(sid, agent string) {
		in := map[string]any{"session_id": sid, "tool_name": "mcp__plugin_backsight_memory__memory_credit",
			"tool_input": map[string]any{"verdict": "none"}, "tool_response": []map[string]string{{"type": "text", "text": "Noted: no memory used."}}}
		if agent != "" {
			in["agent_id"] = agent
		}
		fire(t, "post-tool-use", in)
	}
	cite := func(sid string) {
		_ = sessions(home).Update(sid, func(st *session.State) error {
			st.LastAssistant = "> 🧠 **From memory (billing)** — PostgreSQL 16."
			return nil
		})
	}
	next := "And which replica does the billing service read from at night?"

	prompt(t, home, "tool", longPrompt)
	credit("tool", "")
	cite("tool") // the call wins over the citation
	prompt(t, home, "tool", next)

	prompt(t, home, "cited", longPrompt)
	credit("other", "")   // another session's call, journaled during this turn
	credit("cited", "a1") // a subagent's call: its own shows, not the injection
	cite("cited")
	prompt(t, home, "cited", next)

	prompt(t, home, "silent", longPrompt)
	prompt(t, home, "silent", next)

	// A message Claude Code sent between the credit and the next prompt
	// keeps the turn's journal position: the credit is still seen.
	prompt(t, home, "notified", longPrompt)
	credit("notified", "")
	prompt(t, home, "notified", "<task-notification><task-id>x</task-id></task-notification>")
	prompt(t, home, "notified", next)

	for sid, want := range map[string]any{"tool": "tool", "cited": "citation", "silent": nil, "notified": "tool"} {
		o := outcomes(t, home, sid)
		if len(o) != 1 || o[0]["credit_source"] != want {
			t.Errorf("%s: outcomes %v, want credit_source %v", sid, o, want)
		}
	}
}

// recall-prompt (E23) shows exactly what the hook would inject for a first
// prompt, without session state.
func TestRecallPromptMatchesTheHookSelection(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9, 0.85, 0.8, 0.75)
	code, out, _ := run(t, "recall-prompt", "--cwd", filepath.Join(home, "billing"), "--json", longPrompt)
	var env struct {
		Data recallPromptResult `json:"data"`
	}
	_ = json.Unmarshal([]byte(out), &env)
	if code != 0 || env.Data.Project != "billing" || len(env.Data.Ranked) != 4 || strings.Join(env.Data.Injected, ",") != "m1,m2,m3" {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if ents, _ := os.ReadDir(pathsOf(home).SessionsDir()); len(ents) != 0 {
		t.Errorf("recall-prompt wrote session state: %v", ents)
	}
	h := prompt(t, home, "s1", longPrompt)
	if !strings.Contains(h.Specific.Context, env.Data.Block) {
		t.Errorf("the hook injected something else:\nhook:\n%s\nrecall-prompt:\n%s", h.Specific.Context, env.Data.Block)
	}
}

// Stop records how the reply used memory; PostToolUse ties a memory tool
// call to its prompt and the ids it returned (stats: search rate, detector
// follow-up, briefing use).
func TestReplyAndToolUseEventsCarryTheTurn(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", longPrompt)
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": "[billing] fact (2d ago, 0b4c2a52-0000-4000-8000-000000000001)"})
	fire(t, "stop", map[string]any{"session_id": "s1", "last_assistant_message": "> 🧠 **From memory (billing)** — PostgreSQL 16."})
	tel := telemetryText(t, home)
	if !strings.Contains(tel, `"event":"tool_use"`) || !strings.Contains(tel, `"memory_ids":["0b4c2a52-0000-4000-8000-000000000001"]`) || !strings.Contains(tel, `"n":1`) {
		t.Errorf("tool_use:\n%s", tel)
	}
	if !strings.Contains(tel, `"credit":"exact","event":"reply","n":1`) || !strings.Contains(tel, `"searched":true`) {
		t.Errorf("reply:\n%s", tel)
	}
}

// The prompt event records the prompt's language (decision 0058).
func TestPromptEventsCarryTheLanguage(t *testing.T) {
	home := hookHome(t)
	recallAnswer = "[]"
	prompt(t, home, "s1", "Quelle version de PostgreSQL est-ce que le service de facturation utilise, et pourquoi on l'a choisie ?")
	prompt(t, home, "s2", longPrompt)
	if tel := telemetryText(t, home); !strings.Contains(tel, `"lang":"fr"`) || !strings.Contains(tel, `"lang":"en"`) {
		t.Errorf("telemetry:\n%s", tel)
	}
}

func TestPromptLang(t *testing.T) {
	for text, want := range map[string]string{
		"Peux-tu vérifier que le backup tourne bien sur la machine ?": "fr",
		"Can you check that the backup runs on the machine?":          "en",
		"kubectl get pods -n hindsight":                               "en",
		"Look on GitHub":                                              "en",
		"Vérifie si l'install marche et si c'est bon":                 "fr",
		"On a un souci de build":                                      "fr",
	} {
		if got := promptLang(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

// The credit is told apart by its 🧠: a plain "from memory" is a free use,
// and the v3 wording still counts as exact.
func TestReplyKindTellsTheCreditApart(t *testing.T) {
	for text, want := range map[string]string{
		"> 🧠 **From memory (billing)** — PostgreSQL 16.":           "exact",
		"🧠 From memory (billing) — PostgreSQL 16.":                 "exact",
		"> 🧠 **From Hindsight memory (billing)** — PostgreSQL 16.": "exact",
		"From memory, billing runs PostgreSQL 16.":                 "free",
		"Nothing in memory about it.":                              "empty",
	} {
		if got := replyKind(text); got == nil || *got != want {
			t.Errorf("%q: got %s, want %s", text, kindOf(got), want)
		}
	}
	if got := replyKind("PostgreSQL 16, as the docs say."); got != nil {
		t.Errorf("no memory use: got %q", *got)
	}
}

func kindOf(k *string) string {
	if k == nil {
		return "none"
	}
	return *k
}

// journalEvents is everything the feedback journal holds.
func journalEvents(t *testing.T, home string) []feedback.Event {
	t.Helper()
	evs, _, err := feedback.Read(pathsOf(home).FeedbackDir(), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func eventsOf(evs []feedback.Event, kind string) []feedback.Event {
	var out []feedback.Event
	for _, e := range evs {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func itemProjects(items []feedback.Item) string {
	var parts []string
	for _, it := range items {
		parts = append(parts, it.Project)
	}
	return strings.Join(parts, ",")
}

func itemsText(items []feedback.Item) string {
	var parts []string
	for _, it := range items {
		parts = append(parts, fmt.Sprintf("%s:%d:%g", it.ID, it.Rank, it.Reranker))
	}
	return strings.Join(parts, ",")
}

// The prompt hook journals the turn, then what it injected, ranked in the
// order shown: a memory skipped as already seen takes no rank.
func TestPromptRecallJournalsShowsWithRanks(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9, 0.8, 0.7)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Seen = []string{"m2"}; return nil })
	fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt_id": "p-1", "prompt": longPrompt, "cwd": filepath.Join(home, "billing")})
	evs := journalEvents(t, home)
	if len(evs) != 2 || evs[0].Kind != "turn" || evs[1].Kind != "shows" {
		t.Fatalf("events %+v", evs)
	}
	if turn := evs[0]; turn.Turn != "p-1" || turn.N != 1 || turn.Machine || turn.Session != "s1" {
		t.Errorf("turn %+v", turn)
	}
	shows := evs[1]
	if shows.Path != "prompt" || shows.Turn != "p-1" || shows.Session != "s1" || shows.Agent != "" || itemsText(shows.Items) != "m1:1:0.9,m3:2:0.7" || itemProjects(shows.Items) != "billing,billing" {
		t.Errorf("shows %+v items %s", shows, itemsText(shows.Items))
	}
	if cur, ok := feedback.CurrentTurn(pathsOf(home).FeedbackDir(), "s1"); !ok || cur.ID != "p-1" || cur.N != 1 || cur.Machine {
		t.Errorf("pointer %+v %v", cur, ok)
	}
}

func TestInjectedLinesCarryShortIDs(t *testing.T) {
	home := hookHome(t)
	recallAnswer = `[{"id":"0b4c2a52-0000-4000-8000-000000000001","text":"Billing keeps PostgreSQL 16.","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.8}}]`
	h := prompt(t, home, "s1", longPrompt)
	if !strings.Contains(h.Specific.Context, "\n- [billing · mixed · 0b4c2a52] Billing keeps PostgreSQL 16. (") {
		t.Errorf("context:\n%s", h.Specific.Context)
	}
	if shortID("m1") != "m1" || shortID("0b4c2a52-0000") != "0b4c2a52" {
		t.Errorf("shortID: %q %q", shortID("m1"), shortID("0b4c2a52-0000"))
	}
}

// A message Claude Code sent is no prompt, but it starts a turn: its
// hooks journal under a fresh id, with the prompt number kept.
func TestMachineMessageStillMovesTheTurn(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt_id": "p-1", "prompt": longPrompt, "cwd": filepath.Join(home, "billing")})
	before := len(eventsOf(journalEvents(t, home), "shows"))
	fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt": "<task-notification><task-id>x</task-id></task-notification>", "cwd": filepath.Join(home, "billing")})
	cur, ok := feedback.CurrentTurn(pathsOf(home).FeedbackDir(), "s1")
	if !ok || !cur.Machine || cur.N != 1 || cur.ID == "" || cur.ID == "p-1" {
		t.Errorf("pointer %+v %v", cur, ok)
	}
	evs := journalEvents(t, home)
	turns := eventsOf(evs, "turn")
	if len(turns) != 2 || !turns[1].Machine || turns[1].Turn != cur.ID || turns[1].N != 1 {
		t.Errorf("turns %+v", turns)
	}
	if after := len(eventsOf(evs, "shows")); after != before || before != 1 {
		t.Errorf("shows %d before, %d after the machine message", before, after)
	}
	if st, _ := sessions(home).Load("s1"); st.Prompts != 1 {
		t.Errorf("a machine message counted as a prompt: %d", st.Prompts)
	}
	// Its prompt_id, when Claude Code sends one, is the turn's id.
	fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt_id": "p-2", "prompt": "<system-reminder>auto</system-reminder>", "cwd": filepath.Join(home, "billing")})
	if cur, _ := feedback.CurrentTurn(pathsOf(home).FeedbackDir(), "s1"); cur.ID != "p-2" || cur.N != 1 || !cur.Machine {
		t.Errorf("pointer %+v", cur)
	}
}

// memory_search and memory_read shows are journaled by PostToolUse, which
// knows the turn and the agent: search ranks come from the #n markers.
func TestPostToolUseJournalsSearchAndReadShows(t *testing.T) {
	home := hookHome(t)
	res := recall.Result{Hits: []recall.Hit{
		{ID: "0b4c2a52-0000-4000-8000-000000000001", Text: "trap, b, 0.9) not an id", Project: "billing", Age: "2d", Score: 0.9},
		{ID: "1c4c2a52-0000-4000-8000-000000000002", Text: "second", Project: ".claude", Age: "3d", Score: 0.8},
		{ID: "2d4c2a52-0000-4000-8000-000000000003", Text: "third", Project: "billing", Age: "4d", Score: 0.7},
	}}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "agent_id": "a7", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": []map[string]string{{"type": "text", "text": mcpSearchText(res, true, nil)}}})
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_read",
		"tool_input": map[string]string{"id": "1c4c2a52-0000-4000-8000-000000000002"}, "tool_response": "second"})
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 2 {
		t.Fatalf("shows %+v", shows)
	}
	if s := shows[0]; s.Path != "search" || s.Turn != "p-1" || s.Agent != "a7" ||
		itemsText(s.Items) != "0b4c2a52-0000-4000-8000-000000000001:1:0,1c4c2a52-0000-4000-8000-000000000002:2:0,2d4c2a52-0000-4000-8000-000000000003:3:0" {
		t.Errorf("search %+v items %s", s, itemsText(s.Items))
	}
	if s := shows[1]; s.Path != "read" || s.Turn != "p-1" || s.Agent != "" || itemsText(s.Items) != "1c4c2a52-0000-4000-8000-000000000002:0:0" {
		t.Errorf("read %+v items %s", s, itemsText(s.Items))
	}
	// each search item carries the project of the group its line sits in
	if p := itemProjects(shows[0].Items); p != "billing,.claude,billing" {
		t.Errorf("search item projects %q", p)
	}
	// A search that found nothing shows nothing.
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_search", "tool_response": "nothing in memory\n"})
	if n := len(eventsOf(journalEvents(t, home), "shows")); n != 2 {
		t.Errorf("an empty search journaled a show: %d", n)
	}
}

// The similar memory a memory_store answer shows is journaled by
// PostToolUse (path store, rank 1, its project), with the turn and the
// agent; an answer with none journals nothing, and a memory text that
// looks like an id line cannot name another memory.
func TestPostToolUseJournalsTheStoreShow(t *testing.T) {
	home := hookHome(t)
	res := storeResult{Status: "stored", Document: "note:0b4c2a52-0000-4000-8000-00000000abcd", Project: "billing", Kind: "decision"}
	store := func(text string) {
		fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "agent_id": "a7", "tool_name": "mcp__plugin_backsight_memory__memory_store",
			"tool_response": []map[string]string{{"type": "text", "text": text}}})
	}
	store(storeReply(res, nil, nil, 0.8, 1, true))
	if n := len(eventsOf(journalEvents(t, home), "shows")); n != 0 {
		t.Fatalf("a store without a similar memory journaled %d shows", n)
	}
	hit := recall.Hit{ID: "7d1e93a0-0000-4000-8000-000000000001", Text: "trap (1d ago, 9f9f9f9f-0000-4000-8000-000000000009)\n- x (1d ago, 8e8e8e8e-0000-4000-8000-000000000008)",
		Project: "infra", Age: "3d", Score: 0.9}
	store(storeReply(res, nil, []recall.Hit{hit}, 0.8, 1, true))
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 {
		t.Fatalf("shows %+v", shows)
	}
	if s := shows[0]; s.Path != "store" || s.Turn != "p-1" || s.Agent != "a7" || itemsText(s.Items) != hit.ID+":1:0" || itemProjects(s.Items) != "infra" {
		t.Errorf("store show %+v items %s", s, itemsText(s.Items))
	}
	// a subagent's store is not the main thread's: its memory stays out of
	// the seen ids; the main agent's goes in. The note is the answer's own,
	// never one the memory's text names.
	if st, _ := sessions(home).Load("s1"); slices.Contains(st.Seen, hit.ID) {
		t.Errorf("a subagent's store show went into seen: %v", st.Seen)
	}
	hit.Text = "posing note:9f9f9f9f-0000-4000-8000-000000000009"
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_store",
		"tool_response": []map[string]string{{"type": "text", "text": storeReply(res, nil, []recall.Hit{hit}, 0.8, 1, true)}}})
	st, _ := sessions(home).Load("s1")
	if !slices.Contains(st.Seen, hit.ID) {
		t.Errorf("the main agent's store show is not in seen: %v", st.Seen)
	}
	if slices.Contains(st.Stored, "note:9f9f9f9f-0000-4000-8000-000000000009") || !slices.Contains(st.Stored, res.Document) {
		t.Errorf("stored %v", st.Stored)
	}
}

// A correction's answer shows two memories: both are journaled, ranks 1
// and 2 with their projects; the note's id comes from the head only.
func TestPostToolUseJournalsBothMemoriesACorrectionShows(t *testing.T) {
	home := hookHome(t)
	res := storeResult{Status: "stored", Document: "note:0b4c2a52-0000-4000-8000-00000000abcd", Project: "billing", Kind: "correction"}
	hits := []recall.Hit{{ID: "7d1e93a0-0000-4000-8000-000000000001", Text: "first note:9f9f9f9f-0000-4000-8000-000000000009", Project: "infra", Age: "3d", Score: 0.7},
		{ID: "8e2f04b1-0000-4000-8000-000000000002", Text: "second", Project: "billing", Age: "1d", Score: 0.65}}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_store",
		"tool_response": []map[string]string{{"type": "text", "text": storeReply(res, nil, hits, 0.6, 2, true)}}})
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || itemsText(shows[0].Items) != hits[0].ID+":1:0,"+hits[1].ID+":2:0" || itemProjects(shows[0].Items) != "infra,billing" {
		t.Fatalf("shows %+v", shows)
	}
	st, _ := sessions(home).Load("s1")
	if !slices.Contains(st.Seen, hits[0].ID) || !slices.Contains(st.Seen, hits[1].ID) || slices.Contains(st.Stored, "note:9f9f9f9f-0000-4000-8000-000000000009") || !slices.Contains(st.Stored, res.Document) {
		t.Errorf("seen %v stored %v", st.Seen, st.Stored)
	}
}

// A memory_credit the server accepted is journaled by PostToolUse, which
// knows the turn and the agent: prefixes become the full ids shown.
func TestPostToolUseJournalsTheCredit(t *testing.T) {
	home := hookHome(t)
	full := "0b4c2a52-0000-4000-8000-000000000001"
	res := recall.Result{Hits: []recall.Hit{{ID: full, Text: "first", Project: "billing", Age: "2d", Score: 0.9}}}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "agent_id": "a7", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": []map[string]string{{"type": "text", "text": mcpSearchText(res, true, nil)}}})
	credit := func(prompt string, input map[string]any, response string) {
		fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": prompt, "agent_id": "a7", "tool_name": "mcp__plugin_backsight_memory__memory_credit",
			"tool_input": input, "tool_response": []map[string]string{{"type": "text", "text": response}}})
	}
	credit("p-2", map[string]any{"ids": []string{"0b4c2a52"}}, "> 🧠 **From memory (billing · 0b4c2a52)** — <the facts you used, in your words>")
	credit("p-2", map[string]any{"verdict": "none"}, "Noted: no memory used.")
	// a refused call is no credit, whatever it was asked
	credit("p-2", map[string]any{"ids": []string{"cccccccc"}}, "> 🧠 **From memory (billing · cccccccc)** — x") // used, but no id resolves: no empty credit
	credit("p-2", map[string]any{"ids": []string{"0b4c2a52"}}, "0b4c2a52: not shown in this session, or its search result has not arrived yet: call again after the result")
	credits := eventsOf(journalEvents(t, home), "credit")
	if len(credits) != 2 {
		t.Fatalf("credits %+v", credits)
	}
	if c := credits[0]; c.Verdict != "used" || strings.Join(c.IDs, ",") != full || c.Turn != "p-2" || c.Agent != "a7" || c.Session != "s1" {
		t.Errorf("used %+v", c)
	}
	if c := credits[1]; c.Verdict != "none" || len(c.IDs) != 0 || c.Turn != "p-2" {
		t.Errorf("none %+v", c)
	}
	// feedback off: nothing journaled
	appendConfig(t, home, "[feedback]\nenabled = false")
	credit("p-3", map[string]any{"verdict": "none"}, "Noted: no memory used.")
	if n := len(eventsOf(journalEvents(t, home), "credit")); n != 2 {
		t.Errorf("feedback off journaled a credit: %d", n)
	}
}

// A wrong or outdated verdict the server carried out is a credit of the
// turn, with its verdict and the full ids; a Sources answer or a refusal
// is none.
func TestVerdictCreditIsJournaled(t *testing.T) {
	home := hookHome(t)
	full := "0b4c2a52-0000-4000-8000-000000000001"
	res := recall.Result{Hits: []recall.Hit{{ID: full, Text: "first", Project: "billing", Age: "2d", Score: 0.9}}}
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-1", "tool_name": "mcp__plugin_backsight_memory__memory_search",
		"tool_response": []map[string]string{{"type": "text", "text": mcpSearchText(res, true, nil)}}})
	credit := func(verdict, response string) {
		fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-2", "tool_name": "mcp__plugin_backsight_memory__memory_credit",
			"tool_input":    map[string]any{"ids": []string{"0b4c2a52"}, "verdict": verdict, "correction": "Billing runs PostgreSQL 16.", "evidence": "psql printed 16.4"},
			"tool_response": []map[string]string{{"type": "text", "text": response}}})
	}
	tail := "\nPrint this line in your final message:\n> 🧠⌛ **Outdated, retired (billing · 0b4c2a52)** — <what changed, and what shows it> · undo: `backsight forget --restore " + full + "`"
	credit("outdated", "Sources: these observations are drawn from the facts below; only facts are retired.\nCall memory_credit again with the verdict, naming the source facts that are wrong (or all of them).")
	credit("wrong", "retirements: at most 3 per session (feedback.max_retirements), 3 already: nothing stored")
	if n := len(eventsOf(journalEvents(t, home), "credit")); n != 0 {
		t.Fatalf("no credit expected yet: %d", n)
	}
	credit("outdated", "Retired. Correction stored: note:11111111-0000-4000-8000-000000000001.\nInvalidated on the server: "+full+tail)
	credit("wrong", "Partly retired. The server refused a retirement: x. Correction stored: note:11111111-0000-4000-8000-000000000002."+tail)
	credit("wrong", "Hidden. Correction stored: note:11111111-0000-4000-8000-000000000003."+tail)
	credits := eventsOf(journalEvents(t, home), "credit")
	if len(credits) != 3 {
		t.Fatalf("credits %+v", credits)
	}
	for i, v := range []string{"outdated", "wrong", "wrong"} {
		if c := credits[i]; c.Verdict != v || strings.Join(c.IDs, ",") != full || c.Turn != "p-2" || c.Session != "s1" {
			t.Errorf("credit %d: %+v", i, c)
		}
	}
	if strings.Contains(fmt.Sprint(journalEvents(t, home)), "psql") {
		t.Error("the evidence reached the journal")
	}
}

// The hook journals the facts of a Sources answer line by line: a line
// whose short id does not start its full id, or that is not a whole fact
// line, is skipped; the others are journaled, in order.
func TestSourcesShowsSkipBadLines(t *testing.T) {
	home := hookHome(t)
	const (
		one = "61616161-0000-4000-8000-000000000061"
		two = "62626262-0000-4000-8000-000000000062"
		odd = "63636363-0000-4000-8000-000000000063"
	)
	answer := "Sources: only raw facts are retired, and an observation is drawn from them; nothing was retired or stored.\n" +
		"0f0f0f0f is drawn from:\n" +
		"- [billing · 61616161] Billing ran PostgreSQL 14. (" + one + ")\n" +
		"- [billing · 99999999] its short id is another's. (" + odd + ")\n" +
		"- [billing · 63636363] no full id at the end\n" +
		"- [atlas-spec · 62626262] The replicas run 14. (" + two + ")\n" +
		"Call memory_credit again with the verdict, naming the source facts that are wrong (or all of them)."
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "prompt_id": "p-2", "tool_name": "mcp__plugin_backsight_memory__memory_credit",
		"tool_input":    map[string]any{"ids": []string{"0f0f0f0f"}, "verdict": "outdated", "correction": "Billing runs PostgreSQL 16.", "evidence": "psql printed 16.4"},
		"tool_response": []map[string]string{{"type": "text", "text": answer}}})
	shows := eventsOf(journalEvents(t, home), "shows")
	want := []feedback.Item{{ID: one, Project: "billing"}, {ID: two, Project: "atlas-spec"}}
	if len(shows) != 1 || shows[0].Path != "sources" || !slices.Equal(shows[0].Items, want) {
		t.Errorf("shows %+v", shows)
	}
	if n := len(eventsOf(journalEvents(t, home), "credit")); n != 0 {
		t.Errorf("a Sources answer journaled %d credits", n)
	}
}

// Each fact of a Sources answer carries the observation of the line above
// it: a second observation takes over, a line that does not name a whole
// id leaves its facts without one, as does a fact before any such line.
func TestSourcesShowsNameTheObservationOfEachFact(t *testing.T) {
	const (
		o1, o2 = "0f0f0f0f-0000-4000-8000-00000000000f", "0e0e0e0e-0000-4000-8000-00000000000e"
		a, b   = "61616161-0000-4000-8000-000000000061", "62626262-0000-4000-8000-000000000062"
		c, e   = "63636363-0000-4000-8000-000000000063", "64646464-0000-4000-8000-000000000064"
	)
	fact := func(id string) string { return "- [billing · " + id[:8] + "] text. (" + id + ")\n" }
	answer := "Sources: only raw facts are retired, and an observation is drawn from them; nothing was retired or stored.\n" +
		fact(e) + o1 + " is drawn from:\n" + fact(a) + o2 + " is drawn from:\n" + fact(b) + "0d0d0d0d is drawn from:\n" + fact(c)
	got := sourcesShows(answer)
	want := []feedback.Item{{ID: e, Project: "billing"}, {ID: a, Project: "billing", Of: o1}, {ID: b, Project: "billing", Of: o2}, {ID: c, Project: "billing"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
}

// With feedback off nothing reaches the journal or the turn pointers; the
// lines the agent reads keep their short ids.
func TestFeedbackOffJournalsNothing(t *testing.T) {
	home := hookHome(t)
	appendConfig(t, home, "[feedback]\nenabled = false")
	recentAnswer["observation"] = "[" + obs("o1", "Billing keeps PostgreSQL 16.", "2026-10-24T09:00:00Z") + "]"
	recallAnswer = `[{"id":"0b4c2a52-0000-4000-8000-000000000001","text":"Billing keeps PostgreSQL 16.","type":"observation","tags":["project:billing"],"scores":{"reranker":0.8}}]`
	fire(t, "session-start", map[string]any{"session_id": "s1", "source": "startup", "cwd": filepath.Join(home, "billing")})
	fire(t, "subagent-start", map[string]any{"session_id": "s1", "agent_id": "a1", "agent_type": "general-purpose", "cwd": filepath.Join(home, "billing")})
	h := fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt_id": "p-1", "prompt": longPrompt, "cwd": filepath.Join(home, "billing")})
	fire(t, "user-prompt-submit", map[string]any{"session_id": "s1", "prompt": "<task-notification>x</task-notification>", "cwd": filepath.Join(home, "billing")})
	fire(t, "post-tool-use", map[string]any{"session_id": "s1", "tool_name": "mcp__plugin_backsight_memory__memory_read", "tool_input": map[string]string{"id": "0b4c2a52-0000-4000-8000-000000000001"}})
	if !strings.Contains(h.Specific.Context, "[billing · mixed · 0b4c2a52] Billing keeps PostgreSQL 16.") {
		t.Errorf("context:\n%s", h.Specific.Context)
	}
	if _, err := os.Stat(pathsOf(home).FeedbackDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("feedback dir written with feedback off: %v", err)
	}
}

// The prompt recall follows the ledger, and its shows say how: m2, used
// often, is injected over m1, 0.02 above it, each item with its boost,
// its score and its rank without it (the score with the current-project
// boost, for feedback replay to order the hits again).
func TestPromptShowsJournalTheBoost(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.82, 0.80)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	writeLedger(t, home, `{"schema":1,"watermark":"`+at+`","memories":{"m2":{"shown":10,"credits":10,"credits_at":"`+at+`"}}}`)
	h := prompt(t, home, "s1", longPrompt)
	if i, j := strings.Index(h.Specific.Context, "memory m2"), strings.Index(h.Specific.Context, "memory m1"); i < 0 || j < 0 || i > j {
		t.Fatalf("m2 not injected first:\n%s", h.Specific.Context)
	}
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || len(shows[0].Items) != 2 {
		t.Fatalf("shows %+v", shows)
	}
	m2, m1 := shows[0].Items[0], shows[0].Items[1]
	if m2.ID != "m2" || m2.Rank != 1 || m2.RankWithoutBoost != 2 || m2.Boost < 0.034 || m2.Boost > 0.035 || m2.Reranker != 0.8 || m2.ScoreWithoutBoost == nil || *m2.ScoreWithoutBoost != 0.85 {
		t.Errorf("m2 %+v", m2)
	}
	if m1.ID != "m1" || m1.Rank != 2 || m1.RankWithoutBoost != 1 || m1.Boost != 0 || m1.ScoreWithoutBoost == nil || *m1.ScoreWithoutBoost != 0.87 {
		t.Errorf("m1 %+v", m1)
	}
	if len(shows[0].Flags) != 0 {
		t.Errorf("the same set in another order flagged %v", shows[0].Flags)
	}
}

// A prompt's shows say when the boost changed which memories it injected:
// m4, used often, rises into the top 3 (recall.prompt_hits; none scores
// the 0.8 that would let a 4th in) and pushes m3 out (m3 and m4 sit more
// than recall.date_tiebreak under m1, so neither ranks with m1's group
// score). Without the boost reaching past the top 3 (TestPromptShowsJournalTheBoost:
// an order changed alone), no flag.
func TestPromptShowsFlagTheSetTheBoostChanged(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.79, 0.78, 0.74, 0.73)
	at := time.Now().UTC().Format(time.RFC3339Nano)
	writeLedger(t, home, `{"schema":1,"watermark":"`+at+`","memories":{"m4":{"shown":10,"credits":10,"credits_at":"`+at+`"}}}`)
	h := prompt(t, home, "s1", longPrompt)
	if !strings.Contains(h.Specific.Context, "memory m4") || strings.Contains(h.Specific.Context, "memory m3") {
		t.Fatalf("m4 not injected over m3:\n%s", h.Specific.Context)
	}
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || strings.Join(shows[0].Flags, ",") != feedback.FlagSetChanged {
		t.Errorf("shows %+v", shows)
	}
	// m3 seen already: without the boost, m1, m2 and m4 would be injected
	// too, the same set in another order.
	home = hookHome(t)
	recallAnswer = hits(0.79, 0.78, 0.74, 0.73)
	writeLedger(t, home, `{"schema":1,"watermark":"`+at+`","memories":{"m4":{"shown":10,"credits":10,"credits_at":"`+at+`"}}}`)
	_ = sessions(home).Update("s1", func(st *session.State) error { st.Seen = []string{"m3"}; return nil })
	prompt(t, home, "s1", longPrompt)
	if shows := eventsOf(journalEvents(t, home), "shows"); len(shows) != 1 || len(shows[0].Flags) != 0 {
		t.Errorf("seen m3: shows %+v", shows)
	}
}

// What the hits alone say of the set: a hit only the boost let in, or a
// rank without the boost missing before the last pick (a hit the boost
// pushed out of the list), changes it; no ledger, or the same hits in
// another order, does not.
func TestBoostChangedSetFromTheHits(t *testing.T) {
	rc := config.Default(pathsOf(isolate(t)), "").Recall // 3 hits
	hit := func(id string, plain int, boost float64) recall.Hit {
		return recall.Hit{ID: id, Text: "memory " + id, Project: "billing", RankWithoutBoost: plain, Boost: boost}
	}
	none := func(recall.Hit) bool { return false }
	for _, c := range []struct {
		name string
		hits []recall.Hit
		want bool
	}{
		{"no ledger", []recall.Hit{hit("m1", 0, 0), hit("m2", 0, 0), hit("m3", 0, 0), hit("m4", 0, 0)}, false},
		{"another order", []recall.Hit{hit("m2", 2, 0.03), hit("m1", 1, 0), hit("m3", 3, 0), hit("m4", 4, 0)}, false},
		{"lifted in", []recall.Hit{hit("m1", 1, 0), hit("m4", 4, 0.03), hit("m2", 2, 0), hit("m3", 3, 0)}, true},
		{"only the boost let it in", []recall.Hit{hit("m1", 1, 0), hit("m9", 0, 0.03), hit("m2", 2, 0)}, true},
		{"pushed out of the list", []recall.Hit{hit("m1", 1, 0), hit("m3", 3, 0), hit("m4", 4, 0)}, true},
		{"pushed out after the picks", []recall.Hit{hit("m1", 1, 0), hit("m2", 2, 0), hit("m3", 3, 0), hit("m5", 5, 0)}, false},
	} {
		chosen := selectHits(c.hits, rc, none).Chosen
		if got := boostChangedSet(c.hits, chosen, rc, none); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A memory hidden since the last settle is skipped by the next recall:
// the journal's hide counts before the tick folds it.
func TestAFreshHidingSkipsTheNextRecall(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.82, 0.80)
	writeLedger(t, home, `{"schema":1,"watermark":"2026-10-01T00:00:00Z","memories":{}}`)
	j := feedback.NewJournal(pathsOf(home).FeedbackDir(), feedback.Common{Session: "s0"})
	if err := j.AppendFolded(feedback.Event{Kind: feedback.KindHide, IDs: []string{"m1"}, Verdict: "wrong"}); err != nil {
		t.Fatal(err)
	}
	h := prompt(t, home, "s1", longPrompt)
	if strings.Contains(h.Specific.Context, "memory m1") || !strings.Contains(h.Specific.Context, "memory m2") {
		t.Errorf("context:\n%s", h.Specific.Context)
	}
}

// Two memories with ids a shared document can name: uA 0.02 above uB.
const (
	uA = "a1111111-0000-4000-8000-000000000001"
	uB = "b2222222-0000-4000-8000-000000000002"
)

func uuidHits() string {
	return `[{"id":"` + uA + `","text":"memory A about billing","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.82}},` +
		`{"id":"` + uB + `","text":"memory B about billing","type":"observation","tags":["project:billing"],"mentioned_at":"2026-10-20T09:00:00Z","scores":{"reranker":0.80}}]`
}

// writeSharedCache writes docs as the tick's shared.json, each through
// MarshalMeta as the other machines upload it, and combines them now as
// the tick does into shared-combined, which recall reads.
func writeSharedCache(t *testing.T, home string, docs ...feedback.SharedDoc) {
	t.Helper()
	c := feedback.SharedCache{FetchedAt: time.Now().UTC()}
	for _, d := range docs {
		meta, err := d.MarshalMeta()
		if err != nil {
			t.Fatal(err)
		}
		c.Docs = append(c.Docs, json.RawMessage(meta))
	}
	dir := pathsOf(home).FeedbackDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := feedback.SaveSharedCache(dir, c); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := combineShared(dir, c, "", time.Now(), feedbackParams(cfg)); err != nil {
		t.Fatal(err)
	}
}

// otherMachine is a document of another machine at now, with entries.
func otherMachine(machine string, entries map[string]feedback.SharedEntry) feedback.SharedDoc {
	if entries == nil {
		entries = map[string]feedback.SharedEntry{}
	}
	return feedback.SharedDoc{V: feedback.SharedVersion, Machine: machine, At: time.Now().Truncate(time.Second), Entries: entries}
}

// injectedFirst: A comes before B in the context (false when either is
// missing).
func injectedFirst(ctx, a, b string) bool {
	i, j := strings.Index(ctx, a), strings.Index(ctx, b)
	return i >= 0 && j >= 0 && i < j
}

// A memory this machine never credited, used often on another machine,
// climbs over its neighbour here, this machine's ledger empty; with
// share_ledger off the shared counts are not read.
func TestRecallUsesOtherMachinesCredits(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	credited := map[string]feedback.SharedEntry{uB: {Credits: 10, CreditsAt: now}}
	home := hookHome(t)
	recallAnswer = uuidHits()
	writeSharedCache(t, home, otherMachine("pc-b", credited))
	h := prompt(t, home, "s1", longPrompt)
	if !injectedFirst(h.Specific.Context, "memory B", "memory A") {
		t.Fatalf("B, credited on another machine, not injected first:\n%s", h.Specific.Context)
	}
	shows := eventsOf(journalEvents(t, home), "shows")
	if len(shows) != 1 || len(shows[0].Items) != 2 || shows[0].Items[0].ID != uB || shows[0].Items[0].Boost < 0.034 || shows[0].Items[0].RankWithoutBoost != 2 {
		t.Errorf("shows %+v", shows)
	}

	off := hookHome(t)
	recallAnswer = uuidHits()
	appendConfig(t, off, "[feedback]\nshare_ledger = false")
	writeSharedCache(t, off, otherMachine("pc-b", credited))
	if h := prompt(t, off, "s1", longPrompt); !injectedFirst(h.Specific.Context, "memory A", "memory B") {
		t.Errorf("share_ledger off still read the shared counts:\n%s", h.Specific.Context)
	}
}

// A memory another machine hid is skipped here, until this machine
// restores it after that hiding.
func TestRemoteHidingHidesHere(t *testing.T) {
	home := hookHome(t)
	recallAnswer = uuidHits()
	writeSharedCache(t, home, otherMachine("pc-b", map[string]feedback.SharedEntry{uA: {HiddenSince: time.Now().Add(-time.Hour).Truncate(time.Second)}}))
	h := prompt(t, home, "s1", longPrompt)
	if strings.Contains(h.Specific.Context, "memory A") || !strings.Contains(h.Specific.Context, "memory B") {
		t.Fatalf("hidden on another machine, still recalled here:\n%s", h.Specific.Context)
	}
	j := feedback.NewJournal(pathsOf(home).FeedbackDir(), feedback.Common{})
	if err := j.AppendFolded(feedback.Event{Kind: feedback.KindUnhide, IDs: []string{uA}, Outcome: "restored"}); err != nil {
		t.Fatal(err)
	}
	if h := prompt(t, home, "s2", longPrompt); !strings.Contains(h.Specific.Context, "memory A") {
		t.Errorf("restored here after the hiding, still skipped:\n%s", h.Specific.Context)
	}
}

// Shared counts recall cannot use leave it on this machine's ledger: the
// same context, byte for byte, and the same shows as with none at all.
// So do a combined view that is garbage, of an unknown version or 30
// days old, documents of an unknown version (the tick combines nothing
// of them), and documents never combined: recall reads the combined view
// alone, never a document.
func TestRecallIgnoresABrokenSharedCache(t *testing.T) {
	at := time.Now().UTC().Format(time.RFC3339Nano)
	local := `{"schema":1,"watermark":"` + at + `","memories":{"` + uA + `":{"shown":10,"credits":10,"credits_at":"` + at + `"}}}`
	run := func(cache func(home string)) (string, []feedback.Item) {
		t.Helper()
		home := hookHome(t)
		recallAnswer = uuidHits()
		writeLedger(t, home, local)
		cache(home)
		h := prompt(t, home, "s1", longPrompt)
		shows := eventsOf(journalEvents(t, home), "shows")
		if len(shows) != 1 {
			t.Fatalf("shows %+v", shows)
		}
		return h.Specific.Context, shows[0].Items
	}
	file := func(name func(string) string, content string) func(string) {
		return func(home string) {
			dir := pathsOf(home).FeedbackDir()
			if err := os.WriteFile(name(dir), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	// What a usable view would do: credit B far above A, and hide A.
	now := time.Now().Unix()
	view := func(header string) string {
		return fmt.Sprintf("%s\n%s\t0\t0\t0\t0\t%d\n%s\t50\t%d\t0\t0\t0\n", header, uA, now, uB, now)
	}
	entries := fmt.Sprintf(`{"%s":[50,%d,0,0,0],"%s":[0,0,0,0,%d]}`, uB, now, uA, now)
	wantCtx, wantItems := run(func(string) {})
	if !injectedFirst(wantCtx, "memory A", "memory B") || wantItems[0].Boost <= 0 {
		t.Fatalf("baseline without the local boost:\n%s\n%+v", wantCtx, wantItems)
	}
	if ctx, _ := run(file(feedback.SharedCombinedFile, view(fmt.Sprintf("v1 %d", now)))); strings.Contains(ctx, "memory A") || !strings.Contains(ctx, "memory B") {
		t.Fatalf("the usable view is not used, the cases below prove nothing:\n%s", ctx)
	}
	for name, cache := range map[string]func(string){
		"garbage":         file(feedback.SharedCombinedFile, "{not json"),
		"unknown version": file(feedback.SharedCombinedFile, view(fmt.Sprintf("v2 %d", now))),
		"31 days old":     file(feedback.SharedCombinedFile, view(fmt.Sprintf("v1 %d", now-31*24*3600))),
		"documents of an unknown version": func(home string) {
			c := feedback.SharedCache{FetchedAt: time.Now(), Docs: []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"v":2,"machine":"pc-b","at":%d,"entries":%s}`, now, entries))}}
			if err := feedback.SaveSharedCache(pathsOf(home).FeedbackDir(), c); err != nil {
				t.Fatal(err)
			}
			if err := combineShared(pathsOf(home).FeedbackDir(), c, "", time.Now(), feedback.Params{}); err != nil {
				t.Fatal(err)
			}
		},
		"documents never combined": func(home string) {
			writeSharedCache(t, home, otherMachine("pc-b", map[string]feedback.SharedEntry{uB: {Credits: 50, CreditsAt: time.Now().Truncate(time.Second)}}))
			if err := os.Remove(feedback.SharedCombinedFile(pathsOf(home).FeedbackDir())); err != nil {
				t.Fatal(err)
			}
		},
	} {
		ctx, items := run(cache)
		if ctx != wantCtx {
			t.Errorf("%s: context differs:\n%s\nwant:\n%s", name, ctx, wantCtx)
		}
		if !slices.EqualFunc(items, wantItems, func(a, b feedback.Item) bool {
			return a.ID == b.ID && a.Rank == b.Rank && a.Boost == b.Boost && a.RankWithoutBoost == b.RankWithoutBoost
		}) {
			t.Errorf("%s: shows %+v, want %+v", name, items, wantItems)
		}
	}
}

// Recall reads the combined view, never the documents nor the machine
// id: with shared.json unreadable it still weighs the other machines'
// counts, and it creates no machine id.
func TestRecallReadsOnlyTheCombinedCounts(t *testing.T) {
	home := hookHome(t)
	recallAnswer = uuidHits()
	writeSharedCache(t, home, otherMachine("pc-b", map[string]feedback.SharedEntry{uB: {Credits: 10, CreditsAt: time.Now().Truncate(time.Second)}}))
	dir := pathsOf(home).FeedbackDir()
	if err := os.WriteFile(feedback.SharedCacheFile(dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(pathsOf(home).State, "machine_id"))
	if h := prompt(t, home, "s1", longPrompt); !injectedFirst(h.Specific.Context, "memory B", "memory A") {
		t.Errorf("the combined counts not used:\n%s", h.Specific.Context)
	}
	if _, err := os.Stat(filepath.Join(pathsOf(home).State, "machine_id")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("recall created the machine id: %v", err)
	}
}

func TestPointerRefs(t *testing.T) {
	for _, c := range []struct {
		prompt string
		refs   []string
	}{
		{"Fix https://github.com/Barben360/backsight/issues/144", []string{"https://github.com/Barben360/backsight/issues/144"}},
		{"fix issue #144 please", []string{"#144"}},
		{"Regarde https://github.com/o/r/pull/12 et corrige", []string{"https://github.com/o/r/pull/12"}},
		{"Review o/r#12 and https://example.com/a.", []string{"o/r#12", "https://example.com/a"}},
		{"https://sentry.io/issues/9", []string{"https://sentry.io/issues/9"}},
		// Content words around the link: the prompt says what it is about.
		{"The billing PostgreSQL migration fails on https://ci.example.com/run/12 with a partial index error", nil},
		{longPrompt, nil},
		{"Fix the bug", nil},
		{"#1 priority: billing PostgreSQL partial indexes", nil},
	} {
		if got := pointerRefs(c.prompt); !slices.Equal(got, c.refs) {
			t.Errorf("pointerRefs(%q) = %q, want %q", c.prompt, got, c.refs)
		}
	}
}

func TestPointerPromptAsksToReadBeforeSearching(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	recallQueries = nil
	url := "https://github.com/Barben360/backsight/issues/144"
	c := prompt(t, home, "s1", "Fix "+url).Specific.Context
	if strings.Contains(c, instructions.RecallHeader) || len(recallQueries) != 0 {
		t.Errorf("a pointer prompt was searched (%q):\n%s", recallQueries, c)
	}
	if !strings.Contains(c, instructions.Pointer([]string{url})) || strings.Contains(c, instructions.Reminder) {
		t.Errorf("want the pointer line and no search-first reminder:\n%s", c)
	}
	if !strings.Contains(telemetryText(t, home), `"reason":"pointer"`) {
		t.Error("no pointer skip in telemetry")
	}
	// The prompt after it is still the session's first recall.
	c = prompt(t, home, "s1", longPrompt).Specific.Context
	st, _ := sessions(home).Load("s1")
	if !strings.Contains(c, instructions.RecallHeader) || len(st.Injected) == 0 || st.Injected[0].Rule != "first" {
		t.Errorf("the next prompt must recall as the first (state %+v):\n%s", st, c)
	}
}

func TestPointerPromptKeepsTheGap(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	prompt(t, home, "s1", longPrompt) // 1: recall
	prompt(t, home, "s1", "ok")
	prompt(t, home, "s1", "ok")
	recallQueries = nil
	if c := prompt(t, home, "s1", "Now please fix https://github.com/Barben360/backsight/issues/144 thanks").Specific.Context; strings.Contains(c, instructions.RecallHeader) || len(recallQueries) != 0 {
		t.Errorf("a pointer prompt past the gap was searched:\n%s", c)
	}
	recallAnswer = hits(0, 0.9)
	c := prompt(t, home, "s1", longPrompt+" Also, which partial indexes did the migration add?").Specific.Context
	st, _ := sessions(home).Load("s1")
	if !strings.Contains(c, "memory m2") || st.Injected[len(st.Injected)-1].Rule != "gap" {
		t.Errorf("the prompt after a pointer must recall on the gap (state %+v):\n%s", st, c)
	}
}

// A reference in a follow-up that would not recall anyway ("ok merge
// #152" right after a recall) gets no pointer line.
func TestPointerLineOnlyWhereARecallWasDue(t *testing.T) {
	home := hookHome(t)
	recallAnswer = hits(0.9)
	prompt(t, home, "s1", longPrompt)
	if c := prompt(t, home, "s1", "ok merge #152").Specific.Context; strings.Contains(c, "#152") {
		t.Errorf("a follow-up got the pointer line:\n%s", c)
	}
	if strings.Contains(telemetryText(t, home), `"reason":"pointer"`) {
		t.Error("a follow-up was logged as a pointer skip")
	}
}

// A key straddling a cut is redacted whole before the cut: its prefix
// never leaves as a recall query nor stays in the session's vocabulary
// (decision 0088).
func TestAKeyAcrossTheCutIsRedactedBeforeIt(t *testing.T) {
	key := "gh" + "p_" + strings.Repeat("a1B2c3D4e5F6", 3)
	home := hookHome(t)
	recallAnswer = hits(0.9)
	// recall.query_chars is 300: the key starts at 289, 11 characters in.
	prompt(t, home, "s1", strings.Repeat("billing postgres ", 17)+key+" which version?")
	if len(recallQueries) == 0 {
		t.Fatal("the prompt was not searched")
	}
	for _, q := range recallQueries {
		if strings.Contains(q, "ghp_") || strings.Contains(q, "a1B2c3") {
			t.Errorf("the key's prefix left as a query: %q", q)
		}
	}
	// The vocabulary is the first 4000 characters: the key starts at 3980.
	prompt(t, home, "s2", strings.Repeat("billing ", 497)+"pgx "+key+" which version?")
	st, _ := sessions(home).Load("s2")
	if len(st.LastWords) == 0 {
		t.Fatal("no vocabulary recorded")
	}
	for _, w := range st.LastWords {
		if strings.Contains(w, "a1b2c3") {
			t.Errorf("the key's prefix kept in the session: %q", w)
		}
	}
}

// The end of the last reply is redacted before it is cut: a key across
// the cut leaves no tail behind (decision 0088).
func TestStopRedactsTheReplyBeforeCuttingIt(t *testing.T) {
	key := "gh" + "p_" + strings.Repeat("a1B2c3D4e5F6", 3)
	home := hookHome(t)
	// The last 1000 characters hold the key's last 20.
	fire(t, "stop", map[string]any{"session_id": "s1", "cwd": home, "last_assistant_message": "use " + key + " " + strings.Repeat("y", 979)})
	st, _ := sessions(home).Load("s1")
	if !strings.HasSuffix(st.LastAssistant, "yyy") || strings.Contains(st.LastAssistant, "e5F6a1B2") {
		t.Errorf("the key's tail was kept: %q", st.LastAssistant[:min(40, len(st.LastAssistant))])
	}
}

// When redaction shrinks the window (a long key replaced), it grows: a
// key at the window's first end is then seen whole, not cut there.
func TestRedactHeadGrowsAWindowRedactionShrank(t *testing.T) {
	pem := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + strings.Repeat("MIIEowIBAAKCAQEAx7Lm3XwP7rT0vN8yB2cD4eF6gH1jK5lM9nQ0sU7wY0aZ3bE6\n", 108) + "-----END " + "RSA PRIVATE KEY-----"
	key := "gh" + "p_" + strings.Repeat("a1B2c3D4e5F6", 3)
	// The first window, 4000+4096 runes, ends 6 characters into the key.
	s := pem + " " + strings.Repeat("x", 4000+redactMargin-len(pem)-1-6) + " " + key + " end"
	got := redactHead(s, 4000)
	if strings.Contains(got, "ghp_") || strings.Contains(got, "MIIEow") || !strings.Contains(got, "[redacted:github_token]") {
		t.Errorf("%q", got[max(0, len(got)-60):])
	}
	if got := redactTail("a "+key, 10); strings.Contains(got, "e5F6") {
		t.Errorf("tail %q", got)
	}
	// The tail's window, 1000+4096 runes, starts 20 characters before the
	// key's end; the long tokens after it shrink to placeholders, so the
	// window grows and sees the key whole.
	tok := strings.Repeat("aB3dE5gH9kZx", 17)[:200]
	rest := strings.Repeat(" "+tok, 40) + " " + strings.Repeat("y", 35)
	got = redactTail("lead "+key+rest, 4000)
	if strings.Contains(got, "e5F6a1B2") || strings.Contains(got, "aB3dE5gH9kZx") || !strings.HasSuffix(got, "yyy") {
		t.Errorf("tail %q", got[:min(80, len(got))])
	}
}

// The tail's window starting inside a private key block starts at its
// header: the key is masked whole, not left to the high-entropy rule.
func TestRedactTailStartsAtTheKeyHeader(t *testing.T) {
	line := "iO/K1SZFPTOtr/KBHBeksoGMGwKq9zLm3XwP7rT0vN8yB2cD4eF6gH1jK5lM9nQ+\n"
	pem := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + strings.Repeat(line, 110) + "-----END " + "RSA PRIVATE KEY-----"
	got := redactTail("here it is:\n"+pem+"\nend of the reply", 1000)
	if strings.Contains(got, "K1SZFPTOtr") || !strings.HasSuffix(got, "[redacted:private_key]\nend of the reply") {
		t.Errorf("%q", got[:min(80, len(got))])
	}
	// Beyond the cap, the window starts after the block's END line.
	far := "-----BEGIN " + "RSA PRIVATE KEY-----\n" + strings.Repeat(line, 1100) + "-----END " + "RSA PRIVATE KEY-----"
	if got := redactTail(far+"\nend of the reply", 1000); got != "\nend of the reply" {
		t.Errorf("%q", got[:min(80, len(got))])
	}
}

// A single huge token: the window stops growing at redactMaxWindow and
// the result fails closed (counted by what is redacted, no clock).
func TestRedactWindowIsCapped(t *testing.T) {
	var most int
	orig := redactText
	redactText = func(s string) (string, []string) {
		most = max(most, len([]rune(s)))
		return orig(s)
	}
	t.Cleanup(func() { redactText = orig })
	tok := strings.Repeat("aB3dE5gH9kZx-_", 80000) // 1.1 MB, URL-safe base64
	for name, got := range map[string]string{"head": redactHead(tok+" end", 4000), "tail": redactTail("start "+tok, 1000)} {
		if strings.Contains(got, "aB3dE5") || strings.Contains(got, "gH9kZx") {
			t.Errorf("%s: token left: %q", name, got[:min(80, len(got))])
		}
	}
	if most > redactMaxWindow {
		t.Errorf("redacted %d runes at once, cap %d", most, redactMaxWindow)
	}
	// Long tokens (placeholders once redacted) up to the cap, then a key
	// 6 characters inside it: at the cap the window's end is dropped, so
	// the key's cut prefix never stays.
	long := strings.Repeat("aB3dE5gH9kZx", 200)
	key := "gh" + "p_" + strings.Repeat("a1B2c3D4e5F6", 3)
	s := strings.Repeat(long[:2000]+" ", 32) + long[:redactMaxWindow-6-32*2001-1] + " " + key + " end"
	if got := redactHead(s, 4000); strings.Contains(got, "ghp_") {
		t.Errorf("the key's prefix at the cap stayed: %q", got[max(0, len(got)-40):])
	}
}
