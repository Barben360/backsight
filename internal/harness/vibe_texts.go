package harness

import (
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
)

// Vibe's skills and user-facing strings: the wording dispatch inside
// instructions is block 7 (https://github.com/Barben360/backsight/issues/509,
// 0104 D9: skills invoked /backsight:<name>, retro targets AGENTS.md,
// user-visible texts name Mistral Vibe, never "harness"). Block 3
// implements Skills so the generated plugin carries skills/ from the start
// (0104 D2), as Codex's block 3 did; Texts stays a stub until block 7.

// Texts are the user-visible words about Mistral Vibe. Block 7; empty
// until then.
func (Vibe) Texts() Texts { return Texts{} }

// Skills are backsight's skill files for Mistral Vibe, by path relative
// to the plugin's root: the same skills as Claude Code's, rendered from
// the shared source. The per-harness wording inside instructions
// (SkillsFor's dispatch, SkillRef, the allowed-tools format) is block 7's
// (#509); until it lands the files carry the default wording, which Vibe's
// skill parser accepts without error (unknown frontmatter is ignored,
// allowed-tools is parsed — read on the 3.2.9 wheel,
// vibe/core/skills/models.py). Accepted is not understood: the default
// wording names Claude Code and its comma-separated allowed-tools
// shred under Vibe's whitespace split, so block 7 must re-render before
// this ships to a user.
func (Vibe) Skills(shim string) map[string][]byte {
	return plugin.SkillFilesFor(harnessid.Vibe, shim)
}
