package harness

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Vibe's texts name Mistral Vibe and its home, and no design record.
func TestVibeTextsNameVibe(t *testing.T) {
	x := Vibe{}.Texts()
	for name, s := range map[string]string{"profile flag": x.ProfileFlag, "install command": x.InstallCmd, "install why": x.InstallWhy} {
		if s == "" {
			t.Errorf("%s is empty", name)
		}
		for _, bad := range []string{"harness", "decision", "block ", "SPEC", "Claude", "Codex"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s names %q: %q", name, bad, s)
			}
		}
	}
	if !strings.Contains(x.ProfileFlag, "$VIBE_HOME") || !strings.Contains(x.ProfileFlag, "~/.vibe") {
		t.Errorf("profile flag names no Vibe home: %q", x.ProfileFlag)
	}
	if !strings.Contains(x.InstallCmd, "mistral-vibe") {
		t.Errorf("install command names no Vibe package: %q", x.InstallCmd)
	}
	if !strings.Contains(x.InstallWhy, "Mistral Vibe") {
		t.Errorf("install why names no Mistral Vibe: %q", x.InstallWhy)
	}
}

// Vibe's skill files are Claude Code's six, rendered for Vibe: a name and
// a description only (the wheel parses allowed-tools but never enforces
// them, so none is emitted and every guarantee rides in the text), none
// of Claude Code's or Codex's syntax or names, the skills named as Vibe
// runs them (/backsight:<name>, the plugin namespace), each command on
// the shim.
func TestVibeSkillFilesAreVibes(t *testing.T) {
	const shim = "/data/bin/current"
	vibe, claude := Vibe{}.Skills(shim), Claude{}.Skills(shim)
	if got, want := slices.Sorted(maps.Keys(vibe)), slices.Sorted(maps.Keys(claude)); !slices.Equal(got, want) || len(got) != 6 {
		t.Fatalf("Vibe's skills %v, Claude Code's %v", got, want)
	}
	for path, raw := range vibe {
		file := string(raw)
		keys, body := frontmatter(t, file)
		if !slices.Equal(keys, []string{"name", "description"}) {
			t.Errorf("%s: frontmatter %v, want name and description only", path, keys)
		}
		for _, foreign := range []string{"$ARGUMENTS", "!`", "allowed-tools", "argument-hint", "/reload-plugins",
			"AskUserQuestion", "CLAUDE.md", ".claude/", "Claude", "Bash timeout", "$backsight:", "Codex", "sandbox", "harness"} {
			if strings.Contains(file, foreign) {
				t.Errorf("%s holds a foreign %q:\n%s", path, foreign, file)
			}
		}
		if path == "skills/memory/SKILL.md" || path == "skills/memory-retro/SKILL.md" || path == "skills/doctor/SKILL.md" {
			// these point at another skill, named as Vibe invokes it.
			if !strings.Contains(file, "/backsight:") {
				t.Errorf("%s names no skill the Vibe way:\n%s", path, file)
			}
		}
		if path != "skills/remember/SKILL.md" && !strings.Contains(body, "`"+shim+" ") {
			t.Errorf("%s runs no command on the shim:\n%s", path, body)
		}
	}
	for path, want := range map[string][]string{
		"skills/remember/SKILL.md": {"the `memory_store` tool", "which may retire that memory and give the Updated line"},
		"skills/pause/SKILL.md":    {"`" + shim + " pause`", "`" + shim + " pause --project`", "only when the user asked for it in their own words"},
		"skills/memory-retro/SKILL.md": {"run `git log --oneline -15` and `git branch --show-current`", "/backsight:memory skill", "AGENTS.md",
			"~/.vibe", "never edit those files without that approval", "at most 10"},
		"skills/memory/SKILL.md": {"use /backsight:doctor; to update it, /backsight:update.", "`" + shim + " search", "`" + shim + " stats overview`",
			"the user's message that invoked this skill"},
		"skills/doctor/SKILL.md": {"use /backsight:update.", "`" + shim + " doctor`", "`" + shim + " report`", "ask before running each one",
			"only once the user confirmed"},
		"skills/update/SKILL.md": {"`" + shim + " update apply --plan`", "only once the user agreed", "never start it twice",
			"restart Mistral Vibe", "pins its plugin set"},
	} {
		for _, w := range want {
			if !strings.Contains(string(vibe[path]), w) {
				t.Errorf("%s lacks %q:\n%s", path, w, vibe[path])
			}
		}
	}
}
