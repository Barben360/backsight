package setup

import (
	"testing"
)

// claudeBacklog is a backfill covering Claude Code alone, as before Codex.
func claudeBacklog(n int, cost string) Backlog {
	return Backlog{Tools: []ToolSessions{{Tool: ToolsClaude, Sessions: n}}, Cost: cost}
}

// The backfill question says the tools it covers: Claude Code's as before
// Codex, else each tool with sessions, named.
func TestBackfillQuestionNamesTheTools(t *testing.T) {
	cases := []struct {
		b    Backlog
		want string
	}{
		{claudeBacklog(3, ""), "Send your 3 past sessions to the memory, in the background?"},
		{claudeBacklog(1, ""), "Send your 1 past session to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsCodex, 2}}}, "Send your 2 past Codex sessions to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsVibe, 2}}}, "Send your 2 past Mistral Vibe sessions to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsClaude, 3}, {ToolsCodex, 2}}}, "Send your 5 past sessions (3 Claude Code, 2 Codex) to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsClaude, 3}, {ToolsCodex, 0}}}, "Send your 3 past Claude Code sessions to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsClaude, 0}, {ToolsCodex, 1}}}, "Send your 1 past Codex session to the memory, in the background?"},
		{Backlog{Tools: []ToolSessions{{ToolsClaude, 1}, {ToolsCodex, 1}, {ToolsVibe, 1}}}, "Send your 3 past sessions (1 Claude Code, 1 Codex, 1 Mistral Vibe) to the memory, in the background?"},
	}
	for _, c := range cases {
		qs, _, err := Resolve(Inputs{Codex: true, ClaudeFound: true, Answers: map[string]string{"tools": ToolsBoth}, Backfill: func(string, bool, bool, bool) Backlog { return c.b }})
		if err != nil {
			t.Fatal(err)
		}
		if q := find(t, qs, "backfill"); q.Prompt != c.want || q.Default != "yes" {
			t.Errorf("%+v: %q default %q, want %q", c.b, q.Prompt, q.Default, c.want)
		}
	}
	qs, _, _ := Resolve(Inputs{Codex: true, ClaudeFound: true, Answers: map[string]string{"tools": ToolsBoth}, Backfill: func(string, bool, bool, bool) Backlog {
		return Backlog{Tools: []ToolSessions{{ToolsClaude, 0}, {ToolsCodex, 0}}}
	}})
	if has(qs, "backfill") {
		t.Error("asked with no session to send")
	}
}

// The estimate is asked for the tools this setup wires: Codex alone gets
// the question too (before Codex it was Claude Code's only), with the same
// defaults; a server-only host is asked nothing.
func TestBackfillFollowsTheToolsAnswer(t *testing.T) {
	cases := []struct {
		tools                      string
		wantClaude, wantCdx, wantV bool
	}{
		{ToolsClaude, true, false, false},
		{ToolsCodex, false, true, false},
		{ToolsVibe, false, false, true},
		{ToolsBoth, true, true, false},
		{ToolsClaude + "," + ToolsCodex + "," + ToolsVibe, true, true, true},
	}
	for _, c := range cases {
		var claude, codex, vibe, asked bool
		qs, _, err := Resolve(Inputs{Codex: true, Vibe: true, ClaudeFound: true, Answers: map[string]string{"tools": c.tools}, Backfill: func(_ string, cl, cx, vb bool) Backlog {
			claude, codex, vibe, asked = cl, cx, vb, true
			return Backlog{Tools: []ToolSessions{{ToolsCodex, 4}}, Cost: "≈ $0.10"}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if !asked || claude != c.wantClaude || codex != c.wantCdx || vibe != c.wantV || !has(qs, "backfill") {
			t.Errorf("tools=%s: asked %v for claude %v codex %v vibe %v, question %v", c.tools, asked, claude, codex, vibe, has(qs, "backfill"))
		}
	}
	qs, _, _ := Resolve(Inputs{Codex: true, ClaudeFound: true, Answers: map[string]string{"tools": ToolsCodex, "provider": "claude-code"},
		Backfill: func(string, bool, bool, bool) Backlog { return Backlog{Tools: []ToolSessions{{ToolsCodex, 4}}} }})
	if q := find(t, qs, "backfill"); q.Default != "no" || q.Options[0].Caveat == "" {
		t.Errorf("subscription, Codex alone: %+v", q)
	}
	asked := false
	_, _, _ = Resolve(Inputs{Codex: true, Answers: map[string]string{"role": "server"}, Backfill: func(string, bool, bool, bool) Backlog { asked = true; return claudeBacklog(1, "") }})
	if asked {
		t.Error("a server-only host estimated a backfill")
	}
}

// The tools answer reads the same however it is written: the legacy "both"
// alias, any id order, extra whitespace and duplicates all canonicalize,
// and an unknown id is refused naming the known ones.
func TestToolsAnswerCanonicalizes(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{ToolsClaude, ToolsClaude},
		{ToolsBoth, ToolsClaude + "," + ToolsCodex},
		{ToolsCodex + "," + ToolsClaude, ToolsClaude + "," + ToolsCodex},
		{" " + ToolsVibe + " , " + ToolsClaude + " ", ToolsClaude + "," + ToolsVibe},
		{ToolsClaude + "," + ToolsClaude, ToolsClaude},
		{ToolsBoth + "," + ToolsVibe, ToolsClaude + "," + ToolsCodex + "," + ToolsVibe},
		{ToolsVibe + "," + ToolsCodex + "," + ToolsClaude, ToolsClaude + "," + ToolsCodex + "," + ToolsVibe},
	}
	for _, c := range cases {
		if got := canonicalToolsAnswer(c.in); got != c.want {
			t.Errorf("canonicalToolsAnswer(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if err := ToolsAnswer("cursor"); err == nil {
		t.Error("ToolsAnswer(cursor) accepted")
	}
	// A non-empty answer naming no tool is refused, not silently nothing.
	for _, v := range []string{",", " , ", ",,"} {
		if err := ToolsAnswer(v); err == nil {
			t.Errorf("ToolsAnswer(%q) accepted", v)
		}
		if _, _, err := Resolve(Inputs{Answers: map[string]string{"tools": v}}); err == nil {
			t.Errorf("Resolve accepted tools=%q", v)
		}
	}
	// An unknown id is refused at Resolve too, not silently ignored.
	if _, _, err := Resolve(Inputs{Answers: map[string]string{"tools": "cursor"}}); err == nil {
		t.Error("Resolve accepted tools=cursor")
	}
	if err := ToolsAnswer(ToolsClaude + "," + ToolsCodex + "," + ToolsVibe); err != nil {
		t.Errorf("ToolsAnswer(three): %v", err)
	}
	// A recorded legacy answer still resolves: "both" reads as the pair.
	qs, _, err := Resolve(Inputs{Codex: true, ClaudeFound: true, Saved: map[string]string{"tools": ToolsBoth}, Backfill: func(string, bool, bool, bool) Backlog { return Backlog{} }})
	if err != nil {
		t.Fatal(err)
	}
	if q := find(t, qs, "tools"); q.Value != ToolsClaude+","+ToolsCodex {
		t.Errorf("saved both resolved to %q", q.Value)
	}
}
