package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// Without Mistral Vibe, setup is as it was: no tools question, and an
// answer asking for Vibe refused.
func TestSetupWithoutVibeAsksNothingOfIt(t *testing.T) {
	setupMachine(t)
	code, out, _ := run(t, "setup", "--questions", "--json")
	env := parseSetup(t, out)
	if code != output.OK || slices.Contains(setupQuestionIDs(env.Data.Questions), "tools") {
		t.Errorf("exit %d, questions %v", code, setupQuestionIDs(env.Data.Questions))
	}
	if code, out, _ := run(t, "setup", "--answer", "tools=vibe", "--questions", "--json"); code != output.Usage || !strings.Contains(out, "vibe command was not found") {
		t.Errorf("tools=vibe without vibe: exit %d %s", code, out)
	}
}

// With Mistral Vibe there, the tools question is asked, defaulting to
// every tool found; Vibe alone skips Claude Code's questions.
func TestSetupWithVibeAsksWhichTools(t *testing.T) {
	setupMachine(t)
	withVibeRunner(t, "3.2.9")
	code, out, _ := run(t, "setup", "--questions", "--json")
	env := parseSetup(t, out)
	ids := setupQuestionIDs(env.Data.Questions)
	if code != output.OK || !slices.Contains(ids, "tools") {
		t.Fatalf("exit %d, questions %v", code, ids)
	}
	for _, q := range env.Data.Questions {
		if q.ID == "tools" && q.Default != setup.ToolsClaude+","+setup.ToolsVibe {
			t.Errorf("tools default %q", q.Default)
		}
	}
	// Vibe alone: no Claude Code question.
	_, out, _ = run(t, "setup", "--answer", "tools=vibe", "--questions", "--json")
	if ids := setupQuestionIDs(parseSetup(t, out).Data.Questions); slices.Contains(ids, "retention") || !slices.Contains(ids, "tools") {
		t.Errorf("tools=vibe: %v", ids)
	}
	// The legacy "both" alias names Codex, not found here: refused.
	if code, out, _ := run(t, "setup", "--answer", "tools=both", "--questions", "--json"); code != output.Usage {
		t.Errorf("tools=both without codex: exit %d %s", code, out)
	}
}

// Setup for Vibe alone: Claude Code's steps skipped, Vibe wired, the
// pre-flight checks Vibe, not Claude Code; setup --undo then removes the
// plugin and gives the config back.
func TestSetupWiresVibeAndUndoGivesItBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, steps := setupMachine(t)
	withLLMKey(t, home)
	steps.real["client install"] = true
	withVibeRunner(t, "3.2.9")
	vibeHome := filepath.Join(home, ".vibe")
	vibeStoreIn(t, home) // a past session: the backfill question is asked, yes by default

	code, out, _ := run(t, "setup", "--plan", "--answer", "provider=deepseek", "--answer", "tools=vibe", "--json")
	plan := parseSetup(t, out)
	if code != output.OK || stepsByName(plan.Data.Steps)["vibe"].Status != "planned" ||
		stepsByName(plan.Data.Steps)["client"].Status != "skipped" || len(steps.commands()) != 0 {
		t.Fatalf("plan: exit %d %+v", code, plan.Data.Steps)
	}

	code, out, errOut := run(t, "setup", "--answer", "provider=deepseek", "--answer", "tools=vibe", "--answer", "consent=yes", "--non-interactive", "--json")
	env := parseSetup(t, out)
	if code != output.OK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	var names []string
	for _, s := range env.Data.Steps {
		names = append(names, s.Name)
	}
	if i, j := slices.Index(names, "vibe"), slices.Index(names, "retention"); i < 0 || j < 0 || i != j+1 {
		t.Errorf("step order %v", names)
	}
	by := stepsByName(env.Data.Steps)
	for _, n := range claudeSteps {
		if by[n].Status != "skipped" || !strings.Contains(by[n].Detail, "not among the tools") {
			t.Errorf("%s: %+v", n, by[n])
		}
	}
	if by["vibe"].Status != "done" || by["verify"].Status != "done" {
		t.Errorf("vibe steps %+v %+v", by["vibe"], by["verify"])
	}
	for _, c := range env.Data.Preflight {
		if c.ID == "claude" {
			t.Error("the pre-flight checked Claude Code")
		}
	}
	if !slices.ContainsFunc(env.Data.Preflight, func(c setup.Check) bool { return c.ID == "vibe" && c.Status == setup.OK }) {
		t.Errorf("no Vibe check: %+v", env.Data.Preflight)
	}
	if !strings.Contains(env.Data.TryFirst, "Mistral Vibe") {
		t.Errorf("try first %q", env.Data.TryFirst)
	}
	// The plugin is generated and the home recorded for the undo.
	if _, err := os.Stat(filepath.Join(vibeHome, "plugins", "backsight", "plugin.json")); err != nil {
		t.Errorf("plugin.json: %v", err)
	}
	rec, _ := setup.Load(pathsOf(home).SetupFile())
	if rec == nil || !slices.Equal(rec.Undo.VibeHomes, []string{vibeHome}) {
		t.Fatalf("record %+v", rec)
	}
	// The verify step ran Vibe's verify alone (one round trip), and the
	// backfill step queued Vibe's sessions.
	var verifies []string
	for _, cmd := range steps.commands() {
		if strings.HasPrefix(cmd, "verify") {
			verifies = append(verifies, cmd)
		}
	}
	if !slices.Equal(verifies, []string{"verify --vibe"}) {
		t.Errorf("verify runs %v", verifies)
	}
	if !slices.ContainsFunc(steps.commands(), func(cmd string) bool {
		return strings.HasPrefix(cmd, "retain backfill --queue --tools vibe")
	}) {
		t.Errorf("backfill command: %v", steps.commands())
	}

	code, out, errOut = run(t, "setup", "--undo", "--json")
	if code != output.OK {
		t.Fatalf("undo: exit %d %s %s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(vibeHome, "plugins", "backsight")); !os.IsNotExist(err) {
		t.Error("the plugin directory is left")
	}
	// The approval keys are gone (the config editor deletes a file that
	// becomes empty).
	raw, err := os.ReadFile(filepath.Join(vibeHome, "config.toml"))
	if err == nil {
		if missing, err := vibecfg.ApprovalKeysMissing(raw); err != nil || len(missing) != 4 {
			t.Errorf("approval keys after undo: missing %v, err %v\n%s", missing, err, raw)
		}
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if c := st.ClientOf(harnessid.Vibe); c != nil {
		t.Errorf("the Vibe entry is left: %+v", c)
	}
}

// setup --undo meeting a foreign plugin directory (the user's own plugin
// now lives where backsight's was) says what unblocks — removing the
// directory by hand — instead of offering a rerun no rerun can finish (review
// round 2, residual NIT; the same wording as the two uninstalls).
func TestSetupUndoForeignVibePluginDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, steps := setupMachine(t)
	withLLMKey(t, home)
	steps.real["client install"] = true
	withVibeRunner(t, "3.2.9")
	vibeHome := filepath.Join(home, ".vibe")
	code, out, errOut := run(t, "setup", "--answer", "provider=deepseek", "--answer", "tools=vibe", "--answer", "consent=yes", "--non-interactive", "--json")
	if code != output.OK {
		t.Fatalf("setup: exit %d\n%s\n%s", code, out, errOut)
	}
	pluginDir := filepath.Join(vibeHome, "plugins", "backsight")
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), []byte(`{"name":"mine","author":{"name":"me"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ = run(t, "setup", "--undo", "--json")
	env := parseSetup(t, out)
	if code != output.Partial || env.Error == nil ||
		!strings.Contains(env.Error.Message, "remove that directory by hand") || env.Error.Resume != "" {
		t.Errorf("exit %d %+v", code, env.Error)
	}
	// Nothing was removed: the directory and the approval keys stay for
	// the hand removal, and the home stays recorded for the rerun.
	if _, err := os.Stat(filepath.Join(pluginDir, "plugin.json")); err != nil {
		t.Errorf("the foreign plugin directory was removed: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(vibeHome, "config.toml")); err != nil || !strings.Contains(string(raw), "backsight") {
		t.Errorf("the approval keys were removed before the hand removal: %v %s", err, raw)
	}
	rec, _ := setup.Load(pathsOf(home).SetupFile())
	if rec == nil || !slices.Equal(rec.Undo.VibeHomes, []string{vibeHome}) {
		t.Errorf("the record lost the home: %+v", rec)
	}
	// Once the directory is gone by hand, the rerun finishes.
	if err := os.RemoveAll(pluginDir); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "setup", "--undo", "--json"); code != output.OK {
		t.Errorf("rerun after the hand removal: exit %d %s %s", code, out, errOut)
	}
}

// Both Vibe and Codex: each tool's install step runs after the retention,
// and the verify step runs each tool's verify, one round trip.
func TestSetupWiresVibeAndCodex(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Vibe plugin's Windows form is not ruled yet")
	}
	home, steps := setupMachine(t)
	withLLMKey(t, home)
	steps.real["client install"] = true
	withVibeRunner(t, "3.2.9")
	withCodex(t, home)
	codexHomeWith(t, home, codexStart)

	code, out, errOut := run(t, "setup", "--answer", "provider=deepseek", "--answer", "tools=codex,vibe", "--answer", "consent=yes", "--non-interactive", "--json")
	env := parseSetup(t, out)
	if code != output.OK {
		t.Fatalf("exit %d\n%s\n%s", code, out, errOut)
	}
	by := stepsByName(env.Data.Steps)
	if by["codex"].Status != "done" || by["vibe"].Status != "done" || by["client"].Status != "skipped" {
		t.Errorf("steps %+v %+v %+v", by["codex"], by["vibe"], by["client"])
	}
	var verifies []string
	for _, cmd := range steps.commands() {
		if strings.HasPrefix(cmd, "verify") {
			verifies = append(verifies, cmd)
		}
	}
	if !slices.Equal(verifies, []string{"verify --codex", "verify --vibe --no-round-trip"}) {
		t.Errorf("verify runs %v", verifies)
	}
	if !strings.Contains(by["verify"].Detail, "Codex and Mistral Vibe") {
		t.Errorf("verify detail %q", by["verify"].Detail)
	}
}

// vibeStoreIn copies the shipped Vibe store fixture into home's Vibe home
// and returns the store folder, its files dated before the pinned clock.
func vibeStoreIn(t *testing.T, home string) string {
	t.Helper()
	dst := filepath.Join(home, ".vibe", "logs", "session", "unified", "bcd64888-1c5b-4b27-ad73-82d228501201")
	copyTree(t, "../testdata/vibe/3.2.9/session", dst)
	old := time.Date(2026, 12, 29, 23, 0, 0, 0, time.UTC)
	_ = filepath.Walk(dst, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			_ = os.Chtimes(p, old, old)
		}
		return nil
	})
	return dst
}

// The backfill question covers Vibe's sessions of the home being wired
// (not recorded yet), named; Vibe alone asks it too.
func TestSetupBackfillCountsVibesSessions(t *testing.T) {
	home, _ := setupMachine(t)
	withClock(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	withVibeRunner(t, "3.2.9")
	vibeStoreIn(t, home)
	oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)

	q, ok := backfillQuestion(t, "--answer", "tools=vibe")
	if !ok || q.Prompt != "Send your 1 past Mistral Vibe session to the memory, in the background?" || q.Default != "yes" {
		t.Errorf("tools=vibe: %v %q default %q", ok, q.Prompt, q.Default)
	}
	q, _ = backfillQuestion(t, "--answer", "tools=claude-code,vibe")
	if q.Prompt != "Send your 2 past sessions (1 Claude Code, 1 Mistral Vibe) to the memory, in the background?" {
		t.Errorf("tools=claude-code,vibe: %q", q.Prompt)
	}
	// Claude Code alone, Vibe never wired: its store is not read.
	q, _ = backfillQuestion(t, "--answer", "tools=claude-code")
	if q.Prompt != "Send your 1 past session to the memory, in the background?" {
		t.Errorf("tools=claude-code: %q", q.Prompt)
	}
	// Vibe wired by an earlier run: a rerun for Claude Code alone still
	// covers it.
	wireVibeRecord(t, home)
	q, _ = backfillQuestion(t, "--answer", "tools=claude-code")
	if q.Prompt != "Send your 2 past sessions (1 Claude Code, 1 Mistral Vibe) to the memory, in the background?" {
		t.Errorf("rerun, Vibe wired: %q", q.Prompt)
	}
}

// retain backfill --tools vibe: the queue holds exactly the Vibe store's
// sessions once Vibe is wired; not wired, it refuses naming the install.
func TestRetainBackfillToolsVibe(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	withClock(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	store := vibeStoreIn(t, home)
	oldSession(t, home, "s1", time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC), false)

	if code, out, _ := run(t, "retain", "backfill", "--plan", "--tools", "vibe", "--json"); code != output.NeedsUser || !strings.Contains(out, "client install --vibe") {
		t.Errorf("Vibe not wired: exit %d %s", code, out)
	}
	wireVibeRecord(t, home)
	code, out, errOut := run(t, "retain", "backfill", "--queue", "--tools", "vibe", "--json")
	if code != output.OK {
		t.Fatalf("exit %d %s %s", code, out, errOut)
	}
	st, _ := state.Load(pathsOf(home).StateFile())
	if st.Backfill == nil || !slices.Equal(st.Backfill.Sessions, []string{store}) {
		t.Errorf("queued %+v, want the store %s", st.Backfill, store)
	}
	// A comma list takes both tools' sessions.
	code, out, errOut = run(t, "retain", "backfill", "--queue", "--tools", "claude-code,vibe", "--json")
	if code != output.OK {
		t.Fatalf("both: exit %d %s %s", code, out, errOut)
	}
	st, _ = state.Load(pathsOf(home).StateFile())
	if st.Backfill == nil || len(st.Backfill.Sessions) != 2 || !slices.Contains(st.Backfill.Sessions, store) {
		t.Errorf("both queued %+v", st.Backfill)
	}
	// An unknown tool is refused.
	if code, _, _ := run(t, "retain", "backfill", "--plan", "--tools", "cursor"); code != output.Usage {
		t.Errorf("--tools cursor: exit %d", code)
	}
}
