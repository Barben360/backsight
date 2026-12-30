package instructions

import (
	"fmt"
	"strings"

	"github.com/Barben360/backsight/internal/harnessid"
)

// The words that differ from one coding tool to the next, by harness id
// (internal/harnessid; "" is Claude Code). Claude Code runs a plugin skill
// as /backsight:<name> and reads its arguments, its allowed tools and its
// `!` lines; Codex lists the same skills as backsight:<name>, runs one the
// user names as $backsight:<name> (or picks one by its description), and
// reads SKILL.md as plain instructions: no arguments, no pre-approved
// commands, no command run before the model reads it (decision 0085 D1,
// block 7 https://github.com/Barben360/backsight/issues/282). Mistral Vibe
// runs a plugin skill as /backsight:<name> too — its plugin namespace, the
// generated plugin being named backsight (0104 D9, block 7
// https://github.com/Barben360/backsight/issues/509) — and reads SKILL.md
// as plain instructions like Codex: it parses allowed-tools but never
// enforces them (the wheel's skill tool only returns the body), so the
// guarantees ride in the text.

// isCodex: the words are Codex's.
func isCodex(client string) bool { return client == harnessid.Codex }

// isVibe: the words are Mistral Vibe's.
func isVibe(client string) bool { return client == harnessid.Vibe }

// SkillRef is how the user invokes backsight's skill name in client:
// "/backsight:pause" in Claude Code and in Mistral Vibe (its plugin
// namespace), "$backsight:pause" in Codex.
func SkillRef(client, name string) string {
	if isCodex(client) {
		return "$backsight:" + name
	}
	return "/backsight:" + name
}

// FirstSessionNoticeFor is FirstSessionNotice in client's words: the
// pause skill as client names it. Mistral Vibe shares Claude Code's
// string — its ref is /backsight:<name> too (the plugin namespace),
// 0104 D9 — so the default covers it.
func FirstSessionNoticeFor(client, server, provider string) string {
	if !isCodex(client) {
		return FirstSessionNotice(server, provider)
	}
	return fmt.Sprintf("👋 Memory is on: this session is stored on %s and processed by %s; `%s` stops it for this session, `%s project` for this project.",
		server, provider, SkillRef(client, "pause"), SkillRef(client, "pause"))
}

// UpdateLineFor is UpdateLine in client's words: the update skill as
// client names it. Mistral Vibe shares the default string (its ref is
// /backsight:<name> too), so only Codex's branch rewrites it.
func UpdateLineFor(client, running, latest string, newer int) string {
	line := UpdateLine(running, latest, newer)
	if !isCodex(client) {
		return line
	}
	return strings.Replace(line, "`"+SkillRef(harnessid.ClaudeCode, "update")+"`", "`"+SkillRef(client, "update")+"`", 1)
}

// DriftLineFor is DriftLine for client: its name and the command that
// wires it again. Mistral Vibe's names the --vibe flag block 9 lands
// (#511, which this block precedes); the line is unreachable before that
// flag exists — drift detection needs a recorded Vibe home, which only
// `client install --vibe` creates.
func DriftLineFor(client, what string) string {
	if isVibe(client) {
		return EmojiWarning + " Mistral Vibe wiring drifted (" + what + ") · run `backsight client install --vibe`"
	}
	if !isCodex(client) {
		return DriftLine(what)
	}
	return EmojiWarning + " Codex wiring drifted (" + what + ") · run `backsight client install --codex`"
}
