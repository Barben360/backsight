package harness

import (
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
)

// Vibe's skills and user-facing strings: block 7
// (https://github.com/Barben360/backsight/issues/509), 0104 D9 (skills
// invoked /backsight:<name> as the plugin namespace, retro targets
// AGENTS.md in the project and in Vibe's home, user-visible texts name
// Mistral Vibe, never "harness"). The words that also live in the
// instruction set (the skills, the session's lines) are rendered there
// per harness id (instructions.SkillsFor, SkillRef, FirstSessionNoticeFor,
// DriftLineFor, UpdateLineFor), from the same source as Claude Code's and
// Codex's.

// Texts are the user-visible words about Mistral Vibe.
func (Vibe) Texts() Texts {
	return Texts{
		ProfileFlag: "Mistral Vibe's home (default: $VIBE_HOME, else ~/.vibe)",
		InstallCmd:  "pip install mistral-vibe",
		InstallWhy:  "backsight wires itself into Mistral Vibe through its plugin (hooks, MCP server, skills)",
	}
}

// Skills are backsight's skill files for Mistral Vibe, by path relative
// to the plugin's root: the same six skills as Claude Code's, in Vibe's
// words — SKILL.md with a name and a description only, plain instructions
// (the wheel parses allowed-tools but never enforces them, so none is
// emitted and every guarantee rides in the text), the skills named as
// Vibe runs them (/backsight:<name>, the plugin namespace).
func (Vibe) Skills(shim string) map[string][]byte {
	return plugin.SkillFilesFor(harnessid.Vibe, shim)
}
