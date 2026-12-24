package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/testtool"
)

// mcpCommand runs `backsight <args>` (an mcp command) on an in-memory
// transport and connects a client to it; done gets its exit code once the
// client closed.
func mcpCommand(t *testing.T, args ...string) (*mcp.ClientSession, <-chan int) {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	old := mcpTransport
	mcpTransport = func() mcp.Transport { return st }
	t.Cleanup(func() { mcpTransport = old })
	done := make(chan int, 1)
	go func() {
		code, _, _ := run(t, args...)
		done <- code
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "harness"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cs, done
}

// `mcp --read-only` offers memory_search and memory_read alone: the write
// tools are unknown to it, its texts ask for no credit nor store, and it
// writes nothing, not even with a hook record pairing it to a session
// (which makes the full server journal its searches).
func TestMCPReadOnlyOffersNoWriteAndWritesNothing(t *testing.T) {
	home := devInstall(t, true)
	pointAt(t, home, fakeHindsight(t))
	const id = "0b4c2a52-0000-4000-8000-000000000001"
	recallAnswer = `[{"id":"` + id + `","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"],"scores":{"reranker":0.9}}]`
	memories[id] = `{"id":"` + id + `","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"]}`
	d, _, err := machine()
	if err != nil {
		t.Fatal(err)
	}
	_ = session.WriteLive(d.SessionsDir(), os.Getppid(), session.Live{SessionID: "11111111-2222-4333-8444-555555555555", Cwd: home, Project: "billing", At: time.Now()})
	if err := feedback.SetTurn(d.FeedbackDir(), "11111111-2222-4333-8444-555555555555", feedback.Turn{ID: "p-1", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	buildLedgerDB(t, home) // a plain read-only open would leave -wal and -shm beside it
	before := treeState(t, home)

	cs, done := mcpCommand(t, "mcp", "--read-only")
	names := toolNames(t, cs)
	if len(names) != 2 || names["memory_search"] == "" || names["memory_read"] == "" {
		t.Errorf("tools %v", names)
	}
	if guide := cs.InitializeResult().Instructions; guide == "" || strings.Contains(guide, "memory_store") || strings.Contains(guide, "memory_credit") {
		t.Errorf("instructions %q", guide)
	}
	text, isErr := call(t, cs, "memory_search", map[string]any{"queries": []string{"billing postgres"}})
	if isErr || !strings.Contains(text, "PostgreSQL 16 stays") || strings.Contains(text, "memory_credit") || strings.Contains(text, "Cite what you use") ||
		strings.Contains(text, instructions.FollowUpAsk) {
		t.Errorf("search (error %v):\n%s", isErr, text)
	}
	if text, isErr := call(t, cs, "memory_read", map[string]any{"id": id}); isErr || !strings.Contains(text, "PostgreSQL 16 stays") {
		t.Errorf("read (error %v):\n%s", isErr, text)
	}
	for _, tool := range []string{"memory_store", "memory_credit"} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"kind": "decision", "text": "A fact.", "ids": []string{id}}})
		if err == nil && !res.IsError {
			t.Errorf("%s answered: %+v", tool, res.Content)
		}
	}
	_ = cs.Close()
	<-done
	if diff := diffTrees(before, treeState(t, home)); len(diff) > 0 {
		t.Errorf("the read-only server changed files: %v", diff)
	}
	if tel := telemetryText(t, home); tel != "" {
		t.Errorf("telemetry written:\n%s", tel)
	}
	if retainedContents != nil {
		t.Errorf("sent to the server: %v", retainedContents)
	}

	// The full server, same setup: four tools, and its search journals
	// (what the read-only one must not do).
	cs, done = mcpCommand(t, "mcp")
	if names := toolNames(t, cs); len(names) != 4 {
		t.Errorf("full server: tools %v", names)
	}
	if text, _ := call(t, cs, "memory_search", map[string]any{"queries": []string{"billing postgres"}}); !strings.Contains(text, instructions.FollowUpAsk) {
		t.Errorf("the full server's first search has no follow-up line, so its absence above proves nothing:\n%s", text)
	}
	_ = cs.Close()
	<-done
	if diff := diffTrees(before, treeState(t, home)); len(diff) == 0 {
		t.Error("the full server wrote nothing: the check above proves nothing")
	}
}

// The read-only server refuses what recall refuses: a kept-out project it
// is asked for by name, and everything once its own directory is kept
// out, an exclusion added while it runs included. The refusals name no
// path. The full server serves the user's own sessions: it still answers.
func TestMCPReadOnlyRefusesAKeptOutScope(t *testing.T) {
	const id = "0b4c2a52-0000-4000-8000-000000000001"
	search := func(projects ...string) map[string]any {
		return map[string]any{"queries": []string{"billing postgres"}, "projects": projects}
	}
	for name, setUp := range keptOutByName {
		t.Run(name, func(t *testing.T) {
			home := hookHome(t)
			setUp(t, home)
			recallAnswer = hits(0.9)
			memories[id] = `{"id":"` + id + `","text":"PostgreSQL 16 stays for billing.","type":"observation","tags":["project:billing"]}`
			billing := filepath.Join(home, "billing")
			t.Chdir(billing)
			refused := func(cs *mcp.ClientSession, tool string, args map[string]any, want string) {
				t.Helper()
				recallQueries = nil
				out, isErr := call(t, cs, tool, args)
				if !isErr || !strings.Contains(out, want) || len(recallQueries) != 0 {
					t.Errorf("%s %v: error %v, %d searches\n%s", tool, args, isErr, len(recallQueries), out)
				}
				if strings.Contains(out, home) || strings.Contains(out, "exclude_paths") || strings.Contains(out, ".backsight.toml") {
					t.Errorf("%s %v: the refusal names the exclusion: %s", tool, args, out)
				}
			}
			answered := func(cs *mcp.ClientSession, tool string, args map[string]any) {
				t.Helper()
				if out, isErr := call(t, cs, tool, args); isErr {
					t.Errorf("%s %v: %s", tool, args, out)
				}
			}

			cs, done := mcpCommand(t, "mcp", "--read-only")
			full, fullDone := mcpCommand(t, "mcp")
			for _, project := range []string{"other", "third"} {
				refused(cs, "memory_search", search("shop", project), "project "+project+" is excluded from memory")
				answered(full, "memory_search", search("shop", project))
			}
			answered(cs, "memory_search", search("shop", TransverseKeyword))
			answered(cs, "memory_read", map[string]any{"id": id})

			raw, err := os.ReadFile(pathsOf(home).ConfigFile())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pathsOf(home).ConfigFile(), []byte(strings.Replace(string(raw), "exclude_paths = [", "exclude_paths = ["+testtool.TOMLStr(billing)+", ", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), "exclude_paths = [") {
				appendConfig(t, home, "[privacy]\nexclude_paths = ["+testtool.TOMLStr(billing)+"]")
			}
			refused(cs, "memory_search", search(), "this directory is excluded from memory")
			refused(cs, "memory_search", map[string]any{"queries": []string{"billing postgres"}, "scope": "all"}, "this directory is excluded from memory")
			refused(cs, "memory_read", map[string]any{"id": id}, "this directory is excluded from memory")
			answered(full, "memory_search", search())
			answered(full, "memory_read", map[string]any{"id": id})
			_, _ = cs.Close(), full.Close()
			<-done
			<-fullDone
		})
	}
}

// The project of the directory the read-only server works in was judged
// by its path: another checkout of the same name kept out does not refuse
// it by name, as memory_store does not.
func TestMCPReadOnlyAnswersForItsOwnProject(t *testing.T) {
	home := hookHome(t)
	recordRoot(t, home, "s9", "billing", putDir(t, filepath.Join(home, "clients", "billing"), "retain = false\n"))
	recallAnswer = hits(0.9)
	t.Chdir(filepath.Join(home, "billing"))
	cs, done := mcpCommand(t, "mcp", "--read-only")
	if out, isErr := call(t, cs, "memory_search", map[string]any{"queries": []string{"billing postgres"}, "projects": []string{"billing"}}); isErr {
		t.Errorf("its own project refused: %s", out)
	}
	_ = cs.Close()
	<-done
}
