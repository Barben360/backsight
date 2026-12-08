//go:build sandbox

package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
)

// The restore guard of the states check on the real server (decision
// 0096 §4, scripts/sandbox.sh): a fact retired then restored, as forget
// --restore does from any PC, shows as restored in its document's
// history, so the check never retires it again; a fact only retired, or
// never touched, does not, and the check still finds the untouched one
// contradicted (the guard, not a check that finds nothing, holds the
// restored one). GitHub is faked: only the server is real.
func TestSandboxStatesCheckSeesARestoreOnTheRealServer(t *testing.T) {
	bh := os.Getenv("SANDBOX_HOME")
	if bh == "" {
		t.Skip("SANDBOX_HOME not set: run scripts/sandbox.sh")
	}
	t.Setenv("BACKSIGHT_HOME", bh)
	d, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(d.ConfigFile(), d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		t.Fatal(err)
	}
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	bank := "sbx-states-" + time.Now().UTC().Format("150405") + "-" + hex.EncodeToString(b)
	t.Cleanup(func() { _ = cl.DeleteBank(context.Background(), bank) })
	if err := cl.CreateBank(ctx, bank, "states check", "sandbox"); err != nil {
		t.Fatal(err)
	}
	// Chunks: each document's text is its one fact, word for word, with
	// no LLM call.
	if err := cl.PatchBankConfig(ctx, bank, map[string]any{"retain_extraction_mode": "chunks", "enable_observations": false}); err != nil {
		t.Fatal(err)
	}
	tags := []string{"project:tool", "kind:state"}
	if err := cl.RetainNow(ctx, bank, []hindsight.RetainItem{
		{Content: "Tool PR #101 is open and not merged.", DocumentID: "note:sbx-restored", Tags: tags},
		{Content: "Tool PR #102 is open and not merged.", DocumentID: "note:sbx-retired", Tags: tags},
		{Content: "Tool PR #103 is open and not merged.", DocumentID: "note:sbx-untouched", Tags: tags},
	}); err != nil {
		t.Fatal(err)
	}
	byDoc := map[string]hindsight.Memory{}
	if err := cl.EachMemory(ctx, bank, "", "", func(m hindsight.Memory) error {
		byDoc[m.DocumentID] = m
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restored, retired, untouched := byDoc["note:sbx-restored"], byDoc["note:sbx-retired"], byDoc["note:sbx-untouched"]
	if restored.ID == "" || retired.ID == "" || untouched.ID == "" {
		t.Fatalf("facts by document: %+v", byDoc)
	}
	for _, m := range []hindsight.Memory{restored, retired} {
		if err := cl.Invalidate(ctx, bank, m.ID, "outdated (sandbox)", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := cl.Invalidate(ctx, bank, restored.ID, "", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		m    hindsight.Memory
		want bool
	}{{restored, true}, {retired, false}, {untouched, false}} {
		got, err := cl.FactRestored(ctx, bank, tc.m.DocumentID, tc.m.ID)
		if err != nil || got != tc.want {
			t.Errorf("FactRestored(%s) = %v %v, want %v", tc.m.DocumentID, got, err, tc.want)
		}
	}

	// The check on the two live facts, as the server lists them now.
	var live []hindsight.Memory
	if err := cl.EachMemory(ctx, bank, "", "", func(m hindsight.Memory) error {
		live = append(live, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fakeGitHubAPI(t, map[string]any{
		"repos/acme/tool/issues/101": ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/102": ghMergedPR("2026-11-04T17:16:40Z"),
		"repos/acme/tool/issues/103": ghMergedPR("2026-11-04T17:16:40Z"),
	})
	res, err := checkStates(ctx, live, []string{"tool"}, githubOwners([]string{"github.com/acme"}), restoreGuard(cl, bank, nil))
	if err != nil {
		t.Fatal(err)
	}
	var outdated []string
	for _, f := range res.Outdated {
		outdated = append(outdated, f.ID)
	}
	if !slices.Equal(outdated, []string{untouched.ID}) || res.Skipped[skipRestored] != 1 || len(live) != 2 {
		t.Errorf("live %d, outdated %v (want only %s), skipped %v (want 1 restored)", len(live), outdated, untouched.ID, res.Skipped)
	}
}
