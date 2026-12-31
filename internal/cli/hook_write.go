package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/hook"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
)

const (
	// subagentAttributionBudget bounds the path rule in SubagentStop (3 s
	// for the whole hook): past it the report keeps its session's project.
	subagentAttributionBudget = 1500 * time.Millisecond
	// subagentAppendMargin is what SubagentStop keeps of its child's
	// deadline once the wait for the outbox lock ends: the append itself
	// (a write and its fsync, up to about 100 ms on a slow disk), the
	// telemetry and the end-of-turn check.
	subagentAppendMargin = 500 * time.Millisecond
	lastReplyChars       = 1000 // the end of the last reply, for the detector and outcomes
)

// appendSubagentNote queues SubagentStop's note; tests read the outbox
// (its lock deadline) it is handed.
var appendSubagentNote = func(ob retain.Outbox, n retain.Note) (bool, error) { return ob.Append(n) }

// spawnDetached starts `backsight <args>` outside the hook's process group,
// so it outlives SessionEnd's 1.5 s budget; tests replace it.
var spawnDetached = func(args ...string) error { return startDetachedTo(nil, args...) }

func init() {
	handlers["pre-tool-use"] = func(ctx context.Context, _ string, input []byte) ([]byte, error) {
		h, ok := newHookEnv(ctx, input, readSide)
		if !ok {
			return nil, nil
		}
		if out := h.gate(); out != nil {
			return out, nil
		}
		return h.injectSession(), nil
	}
	handlers["stop"] = func(ctx context.Context, _ string, input []byte) ([]byte, error) {
		h, ok := newHookEnv(ctx, input, "") // read (detector, outcomes) or write: either side needs it
		if !ok {
			return nil, nil
		}
		return h.stop(), nil
	}
	handlers["subagent-stop"] = func(ctx context.Context, event string, input []byte) ([]byte, error) {
		start := hookChildStart
		if start.IsZero() {
			start = time.Now()
		}
		h, ok := newHookEnv(ctx, input, "")
		if !ok {
			return nil, nil
		}
		return h.subagentStop(hook.KillAt(start, event, input, os.Getenv).Add(-subagentAppendMargin)), nil
	}
	handlers["session-end"] = sessionEnd
}

// sessionEnd spawns the session's flush, doing as little as possible first:
// the whole event has 1.5 s (C06). No project resolution, no client.
func sessionEnd(ctx context.Context, event string, input []byte) ([]byte, error) {
	in, err := harness.FromContext(ctx).DecodeHook(event, input)
	if err != nil || !session.ValidID(in.SessionID) {
		return nil, nil
	}
	cfg, _, err := loadServerConfig()
	if err != nil || !cfg.Components.Write {
		return nil, nil
	}
	if err := spawnDetached("retain", "flush", "--session", in.SessionID); err != nil {
		if d, derr := paths.Default(); derr == nil {
			telemetry.New(d.State, telemetry.Common{V: instructions.Version, Session: in.SessionID, BinaryVersion: buildinfo.Version, Client: harness.FromContext(ctx).ID()}).
				Emit(telemetry.Raw{Name: "spawn_failed", Fields: map[string]any{"error": err.Error()}})
		}
	}
	return nil, nil
}

// injectSession is Vibe's identity injection (0104 D4): a memory tool
// call's arguments gain _backsight_session, the payload's own session id,
// overwriting any model-supplied value and re-marshaling every other
// argument value-preserving, number literals byte-exact (the runtime
// re-validates hook rewrites strictly, so the tools' schemas declare the
// field). The other harnesses name the call's session themselves
// (Codex's _meta, Claude Code's environment) and inject nothing; a call
// that is not a memory tool's, or whose arguments are not an object, is
// left alone — the server fails closed on the absent field.
func (h *hookEnv) injectSession() []byte {
	if h.adapter.ID() != harnessid.Vibe || !strings.HasPrefix(h.in.ToolName, h.adapter.ToolPrefix()) {
		return nil
	}
	var args map[string]any
	if len(h.in.ToolInput) == 0 {
		return nil
	}
	// UseNumber: the round-trip re-marshals every argument value-preserving,
	// number literals byte-exact — a float64 decode would silently round
	// integers past 2^53 and alter the call's own arguments.
	dec := json.NewDecoder(bytes.NewReader(h.in.ToolInput))
	dec.UseNumber()
	if dec.Decode(&args) != nil || args == nil {
		return nil
	}
	args[harness.VibeCallSessionArg] = h.in.SessionID
	raw, err := json.Marshal(args)
	if err != nil {
		return nil
	}
	return h.adapter.EncodeHook(harness.HookOutput{Event: harness.EventPreToolUse, ToolInput: raw})
}

// gate (SPEC §6.2): before AskUserQuestion, if the main agent ran no
// memory tool during this prompt nor since the turn's start (a message
// the user queued meanwhile raises the prompt count, not the turn), deny
// once with the reason alone: no recall, nothing shown (issue 400: the
// memories it used to attach were all returned by the search it asks for).
func (h *hookEnv) gate() []byte {
	if q := h.adapter.QuestionTool(); q == "" || h.in.ToolName != q {
		return nil
	}
	if h.maintenance() || h.breakerOpen() {
		return nil // memory unreachable: never block a question on it
	}
	st, _ := h.store.Load(h.in.SessionID)
	n := st.Prompts
	ev := telemetry.Gate{N: n, Decision: "allow"}
	switch {
	case st.SearchedPromptID == n && n > 0, st.TurnSearched:
		ev.Reason = "searched"
	case st.GatedPrompt == n:
		ev.Reason = "already_gated"
	default:
		ev.Decision, ev.Reason = "deny", "no_search"
	}
	h.tw.Emit(ev)
	if ev.Decision == "allow" {
		return nil
	}
	h.updateSession(func(s *session.State) error { s.GatedPrompt = n; return nil })
	return h.adapter.EncodeHook(harness.HookOutput{Event: harness.EventPreToolUse, Deny: instructions.GateReason})
}

// stop records the end of the last reply (the transcript can lag, C06):
// the detector's approval context and the next outcome's credit; then the
// end-of-turn check, whose block is its answer. No network.
func (h *hookEnv) stop() []byte {
	if paused, _ := session.Paused(h.dirs.SessionsDir(), h.in.SessionID); paused {
		// nothing of the reply is kept, but the turn still ends for the gate
		h.updateSession(func(s *session.State) error { s.TurnSearched = false; return nil })
		return nil
	}
	full := strings.TrimSpace(h.in.LastAssistantMessage)
	credit := ""
	if k := replyKind(full); k != nil {
		credit = *k // over the whole reply: a citation may sit early in a long one
	}
	last := redactTail(full, lastReplyChars)
	ev := telemetry.Reply{Credit: credit}
	h.updateSession(func(s *session.State) error {
		s.LastAssistant, s.LastCredit = last, credit
		ev.N, ev.Searched = s.Prompts, s.Prompts > 0 && s.SearchedPromptID == s.Prompts
		return nil
	})
	if ev.N > 0 {
		h.tw.Emit(ev)
	}
	out := h.creditCheck("", session.JournalMark{})
	if out == nil {
		// The turn ends: the next one searches again before a question. A
		// blocked Stop does not end it: Claude goes on in the same turn.
		h.updateSession(func(s *session.State) error { s.TurnSearched = false; return nil })
	}
	return out
}

// subagentStop queues the subagent's final report (waiting for the outbox
// lock until lockDeadline at most), then runs the end-of-turn check for
// the subagent, whose block is its answer. Only then does the subagent
// leave the session state, and only when the check did not block: a
// blocked subagent goes on, still running for memory_search, and its next
// stop is checked from its start again.
func (h *hookEnv) subagentStop(lockDeadline time.Time) []byte {
	if h.adapter.ID() == harnessid.Vibe && !h.vibeChild() {
		// Not a subagent's event. Vibe wires the child's post_agent with a
		// * matcher, which fires on the main session's and a fork's turns
		// too (0104 D3): only a child's payload is a subagent's
		// (vibeChild). Claude Code and Codex fire SubagentStop for a
		// subagent only.
		return nil
	}
	if !subagentRan(h.in) {
		// An internal helper agent (a tool-call summary): no transcript, no
		// result, no report; but its start was recorded.
		h.subagentStopped(lockDeadline)
		return nil
	}
	h.store.Retry = postToolUseLockWait
	h.updateSession(func(s *session.State) error { s.SubagentDone = true; return nil }) // the approval detector (read side)
	h.queueSubagentReport(lockDeadline)
	var out []byte
	if paused, _ := session.Paused(h.dirs.SessionsDir(), h.in.SessionID); !paused && h.in.AgentID != "" {
		out = h.creditCheck(h.in.AgentID, h.subagentFrom())
	}
	if out == nil {
		h.subagentStopped(lockDeadline)
	}
	return out
}

// queueSubagentReport queues the subagent's final report as a document
// (SPEC §6.2), redacted and capped, honouring the session pause and
// opt-outs, when it passes the report gate (hooks.subagent_report_min_chars).
func (h *hookEnv) queueSubagentReport(lockDeadline time.Time) {
	text := strings.TrimSpace(h.in.LastAssistantMessage)
	if !h.cfg.Components.Write || text == "" || h.in.AgentID == "" {
		return
	}
	if paused, _ := session.Paused(h.dirs.SessionsDir(), h.in.SessionID); paused {
		return
	}
	if out, _ := resolverFor(h.home, h.cfg).OptedOut(h.in.Cwd, h.cfg.Privacy.ExcludePaths); out {
		return
	}
	if h.cfg.Privacy.SkipsEntrypoint(parentEntrypoint(h.in.TranscriptPath)) {
		return // a headless session's subagent (decision 0071 C1)
	}
	text = retain.SubagentReport(text) // redacted and capped, as a reconcile rebuilds it
	// A status report ("Reading x.go") costs an extraction and almost
	// never gives a memory used (decision 0083 C3): counted, not sent.
	if !retain.KeepsSubagentReport(text, h.cfg.Hooks.SubagentReportMinChars) {
		h.tw.Emit(telemetry.Raw{Name: "subagent_report_skipped", Fields: map[string]any{"length": retain.ReportLengthBucket(text), "agent_type": h.in.AgentType}})
		return
	}
	// Named as its directory names it: the send reads the aliases, and
	// knows a folded project's report from its target's own.
	proj := retain.CanonicalProject(h.cfg.Projects.Transverse, h.resolver.WithoutAliases().Project(h.cwd))
	// The report goes to the own repository the subagent's work is in
	// (the path rule, decision 0072), else to its session's project.
	source := ""
	if p := agentTranscriptPath(h.in); p != "" {
		a := attributor(h.dirs, h.cfg, h.resolver)
		// Its budget, cut to the lock deadline: a hook that started late
		// (a spawn slowed by a scan) has its kill close, and the append
		// must come before it. Past the deadline nothing is resolved: the
		// report keeps its session's project, provisional.
		a.Deadline = time.Now().Add(subagentAttributionBudget)
		if lockDeadline.Before(a.Deadline) {
			a.Deadline = lockDeadline
		}
		e, err := a.Subagent(h.in.SessionID, h.in.AgentID, h.in.TranscriptPath, p, proj, h.in.LastAssistantMessage, now())
		if err != nil {
			h.tw.Emit(telemetry.Raw{Name: "attribution_error", Fields: map[string]any{"error": err.Error()}})
		}
		proj, source = a.ReportProject(e), e.Source
		h.tw.Emit(attributionEvent(e))
	}
	n := retain.NewSubagentNote(h.cfg.Server.Bank, h.in.SessionID, h.in.AgentID, h.in.AgentType, proj, text, now())
	n.Attribution, n.HarnessTag = source, h.adapter.Tag()
	ob := notesOutboxFor(h.dirs, h.home, h.cfg)
	ob.LockDeadline = lockDeadline // a lock held past it refuses the note before the kill
	if _, err := appendSubagentNote(ob, n); err != nil {
		h.tw.Emit(telemetry.Retain{Document: n.DocumentID, Items: 1, Status: "failed"})
		return
	}
	h.tw.Emit(telemetry.Retain{Document: n.DocumentID, Items: 1, Status: "queued"})
}

// parentEntrypoint is how the session that ran a subagent was started, read
// from the head of its transcript; "" when unknown.
func parentEntrypoint(path string) string {
	if path == "" {
		return ""
	}
	// read by the harness whose conversation it is: a Codex rollout's
	// originator (codex_exec…), a Claude Code transcript's entrypoint
	return retain.EntrypointOf(retain.HarnessOf(conversationReaders(), path), path)
}

// subagentRan: the subagent wrote its own transcript. Claude Code's
// internal helper agents (UI and Remote Control summaries of tool calls)
// also fire SubagentStop, with a one-line status and no transcript: over
// 1 000 such documents in a day on the author's machine (decision 0071).
func subagentRan(in harness.HookInput) bool {
	return agentTranscriptPath(in) != ""
}

// agentTranscriptPath is the subagent's own transcript, "" when it has
// none.
func agentTranscriptPath(in harness.HookInput) string {
	p := in.AgentTranscriptPath
	if p == "" && in.TranscriptPath != "" && session.ValidID(in.SessionID) && session.ValidID(in.AgentID) {
		p = filepath.Join(strings.TrimSuffix(in.TranscriptPath, ".jsonl"), "subagents", "agent-"+in.AgentID+".jsonl")
	}
	if p == "" {
		return ""
	}
	if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	return p
}
