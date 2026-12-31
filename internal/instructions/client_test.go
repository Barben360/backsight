package instructions

import (
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/harnessid"
)

// Each coding tool names backsight's skills its own way.
func TestSkillRefPerClient(t *testing.T) {
	for client, want := range map[string]string{"": "/backsight:pause", harnessid.ClaudeCode: "/backsight:pause", harnessid.Codex: "$backsight:pause",
		harnessid.Vibe: "/backsight:pause"} { // the plugin namespace, 0104 D9
		if got := SkillRef(client, "pause"); got != want {
			t.Errorf("SkillRef(%q) = %q, want %q", client, got, want)
		}
	}
}

// The session's lines in Codex name its skills and its install command;
// Claude Code's stay exactly what they were.
func TestSessionLinesPerClient(t *testing.T) {
	for _, client := range []string{"", harnessid.ClaudeCode} {
		if got, want := FirstSessionNoticeFor(client, "s", "p"), FirstSessionNotice("s", "p"); got != want {
			t.Errorf("%q notice %q, want %q", client, got, want)
		}
		if got, want := UpdateLineFor(client, "0.1.0", "0.3.0", 3), UpdateLine("0.1.0", "0.3.0", 3); got != want {
			t.Errorf("%q update line %q, want %q", client, got, want)
		}
		if got, want := DriftLineFor(client, "plugin"), DriftLine("plugin"); got != want {
			t.Errorf("%q drift line %q, want %q", client, got, want)
		}
	}
	cases := map[string]struct{ got, want string }{
		"notice": {FirstSessionNoticeFor(harnessid.Codex, "http://srv:8888", "openai"),
			"👋 Memory is on: this session is stored on http://srv:8888 and processed by openai; `$backsight:pause` stops it for this session, `$backsight:pause project` for this project."},
		"update": {UpdateLineFor(harnessid.Codex, "0.1.0", "0.3.0", 3),
			"⬆️ backsight 0.1.0 → 0.3.0 (3 newer) · update here: `$backsight:update` · or in a terminal: `backsight update apply`"},
		"drift": {DriftLineFor(harnessid.Codex, "shim /x missing"), "⚠️ Codex wiring drifted (shim /x missing) · run `backsight client install --codex`"},
		"vibe notice": {FirstSessionNoticeFor(harnessid.Vibe, "http://srv:8888", "mistral"),
			"👋 Memory is on: this session is stored on http://srv:8888 and processed by mistral; `/backsight:pause` stops it for this session, `/backsight:pause project` for this project."},
		"vibe update": {UpdateLineFor(harnessid.Vibe, "0.1.0", "0.3.0", 3),
			"⬆️ backsight 0.1.0 → 0.3.0 (3 newer) · update here: `/backsight:update` · or in a terminal: `backsight update apply`"},
		"vibe drift": {DriftLineFor(harnessid.Vibe, "shim /x missing"), "⚠️ Mistral Vibe wiring drifted (shim /x missing) · run `backsight client install --vibe`"},
	}
	for name, c := range cases {
		if c.got != c.want {
			t.Errorf("Codex %s line\n got %q\nwant %q", name, c.got, c.want)
		}
	}
}

// Codex's skills are Claude Code's, by name, description and order, with
// Codex's words: no argument hint, no allowed tools, none of Claude Code's
// syntax.
// Vibe's skills are Claude Code's six, by name, description and order,
// with Vibe's words: no argument hint, no allowed tools (the wheel parses
// them but never enforces them), none of Claude Code's or Codex's syntax
// or names — the ref string is /backsight:<name> in both Claude Code and
// Vibe (its plugin namespace), so the descriptions are byte-identical.
func TestVibeSkillsMirrorClaudes(t *testing.T) {
	claude, vibe := Skills("/s"), SkillsFor(harnessid.Vibe, "/s")
	if len(claude) != len(vibe) {
		t.Fatalf("%d Vibe skills, %d Claude Code's", len(vibe), len(claude))
	}
	for i, v := range vibe {
		cl := claude[i]
		if v.Name != cl.Name || v.Description != cl.Description {
			t.Errorf("skill %d: %q %q, Claude Code's %q %q", i, v.Name, v.Description, cl.Name, cl.Description)
		}
		if v.ArgumentHint != "" || v.AllowedTools != "" {
			t.Errorf("%s: argument hint %q, allowed tools %q", v.Name, v.ArgumentHint, v.AllowedTools)
		}
		for _, foreign := range []string{"$ARGUMENTS", "!`", "/reload-plugins", "CLAUDE.md", ".claude/", "Claude", "$backsight:", "Codex", "sandbox"} {
			if strings.Contains(v.Body, foreign) {
				t.Errorf("%s holds a foreign %q:\n%s", v.Name, foreign, v.Body)
			}
		}
	}
	// Vibe's own words where they differ from Codex's.
	byName := map[string]string{}
	for _, v := range vibe {
		byName[v.Name] = v.Body
	}
	for name, want := range map[string]string{
		"memory-retro": "AGENTS.md in Mistral Vibe's home (~/.vibe by default)",
		"update":       "restart Mistral Vibe",
		"pause":        "only when the user asked for it in their own words",
		"doctor":       "ask before running each one",
	} {
		if !strings.Contains(byName[name], want) {
			t.Errorf("%s lacks %q:\n%s", name, want, byName[name])
		}
	}
}

// Codex's skills are Claude Code's, by name, description and order, with
// Codex's words: no argument hint, no allowed tools, none of Claude Code's
// syntax.
func TestCodexSkillsMirrorClaudes(t *testing.T) {
	claude, codex := Skills("/s"), SkillsFor(harnessid.Codex, "/s")
	if len(claude) != len(codex) {
		t.Fatalf("%d Codex skills, %d Claude Code's", len(codex), len(claude))
	}
	for i, c := range codex {
		cl := claude[i]
		if c.Name != cl.Name || c.Description != strings.ReplaceAll(cl.Description, "/backsight:", "$backsight:") {
			t.Errorf("skill %d: %q %q, Claude Code's %q %q", i, c.Name, c.Description, cl.Name, cl.Description)
		}
		if c.ArgumentHint != "" || c.AllowedTools != "" {
			t.Errorf("%s: argument hint %q, allowed tools %q", c.Name, c.ArgumentHint, c.AllowedTools)
		}
		for _, claudeOnly := range []string{"$ARGUMENTS", "!`", "/backsight:", "/reload-plugins", "CLAUDE.md", "Claude"} {
			if strings.Contains(c.Body, claudeOnly) {
				t.Errorf("%s holds %q:\n%s", c.Name, claudeOnly, c.Body)
			}
		}
	}
}
