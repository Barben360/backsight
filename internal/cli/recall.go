package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/telemetry"
)

// recallResult is `backsight recall`'s answer, an interface for programs
// (decision 0099 §1): these fields are kept, others may be added.
type recallResult struct {
	Project string   `json:"project"`
	Linked  []string `json:"linked"` // searched with it in the project scope
	IDs     []string `json:"ids"`    // the memories of the block, in its order
	Block   string   `json:"block"`  // "" when nothing passed the floors
	Partial bool     `json:"partial"`
}

// newRecallCmd is `backsight recall`: the prompt hook's recall for one
// prompt, for a program that runs sessions of its own (decision 0099 §1).
// It writes nothing.
func newRecallCmd(e *env) *cobra.Command {
	var cwd, name string
	var fromStdin bool
	cmd := &cobra.Command{
		Use:   "recall [<prompt>… | --stdin] [--cwd <dir> | --project <name>]",
		Short: "The memories the prompt hook would add to one prompt, for programs; writes nothing",
		Args:  usageArgs(cobra.ArbitraryArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			named := cmd.Flags().Changed("project")
			if named && cmd.Flags().Changed("cwd") {
				return &output.Error{Code: output.Usage, Message: "--cwd and --project: give one scope"}
			}
			prompt := strings.Join(args, " ")
			if fromStdin {
				if len(args) > 0 {
					return &output.Error{Code: output.Usage, Message: "the prompt comes from --stdin or from arguments, not both"}
				}
				var err error
				if prompt, err = readPrompt(cmd.Context(), stdin); err != nil {
					return err
				}
			}
			if strings.TrimSpace(prompt) == "" {
				return &output.Error{Code: output.Usage, Message: "no prompt: give it with --stdin or as arguments"}
			}
			name = strings.TrimSpace(name)
			if named && (name == "" || !validProject(name)) {
				return &output.Error{Code: output.Usage, Message: "--project: a project name, at most 64 characters, no control characters"}
			}
			if cmd.Flags().Changed("cwd") {
				if strings.TrimSpace(cwd) == "" {
					return &output.Error{Code: output.Usage, Message: "--cwd: empty: give a directory, or leave it out for the current one"}
				}
				abs, err := filepath.Abs(cwd)
				if fi, serr := os.Stat(abs); err != nil || serr != nil || !fi.IsDir() {
					return &output.Error{Code: output.Usage, Message: "--cwd: not a directory: " + cwd}
				}
				cwd = abs
			}
			h, err := newRecallEnv(cmd.Context(), cwd, name, named)
			if err != nil {
				return err
			}
			_, res := h.searchPrompt(prompt, recallBudget)
			if len(res.Hits) == 0 && searchFailed(res) {
				return &output.Error{Code: output.Blocked, Message: "memory unavailable: " + scopeErrors(res)}
			}
			sel := selectHits(res.Hits, h.cfg.Recall, func(recall.Hit) bool { return false })
			out := recallResult{Project: h.project, Linked: append([]string{}, h.linked...), IDs: []string{}, Block: sel.Block, Partial: !scopesAllOK(res)}
			for _, hit := range sel.Chosen {
				out.IDs = append(out.IDs, hit.ID)
			}
			return e.emit("recall", out, func() string {
				if out.Block == "" {
					return ""
				}
				return out.Block + "\n"
			})
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "the directory whose project to recall for, as the hook resolves it (default: here)")
	cmd.Flags().StringVar(&name, "project", "", "the project to recall for, instead of a directory's (transverse: the shared pool)")
	cmd.Flags().BoolVar(&fromStdin, "stdin", false, "read the prompt from stdin (keeps it out of the process list)")
	return setLook(cmd, lookPlain) // a program reads its output
}

// recallStdinMax is the longest prompt read from stdin: recall cuts its
// query far below it (recall.query_chars), and a longer input is more
// likely a mistake (a file piped in) than a prompt.
const recallStdinMax = 1 << 20

// recallStdinWait bounds the wait for the prompt's end: a program that
// never closes the pipe gets an answer. A variable for the tests.
var recallStdinWait = 10 * time.Second

// readPrompt reads the prompt from in to its end, until ctx ends (a
// signal) or recallStdinWait passed. The read itself cannot be cancelled:
// it is left behind, and ends with the process.
func readPrompt(ctx context.Context, in io.Reader) (string, error) {
	type read struct {
		raw []byte
		err error
	}
	done := make(chan read, 1)
	go func() {
		raw, err := io.ReadAll(io.LimitReader(in, recallStdinMax+1))
		done <- read{raw, err}
	}()
	timer := time.NewTimer(recallStdinWait)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err != nil {
			return "", blocked(r.err)
		}
		if len(r.raw) > recallStdinMax {
			return "", &output.Error{Code: output.Usage, Message: "--stdin: the prompt is over 1 MiB"}
		}
		return string(r.raw), nil
	case <-ctx.Done():
		return "", &output.Error{Code: output.Blocked, Message: "interrupted while reading the prompt from stdin"}
	case <-timer.C:
		return "", &output.Error{Code: output.Usage, Message: fmt.Sprintf("--stdin: no end of input after %s: write the prompt, then close stdin", recallStdinWait)}
	}
}

// scopesAllOK: every scope of r answered.
func scopesAllOK(r recall.Result) bool {
	for _, m := range r.Scopes {
		if !m.OK {
			return false
		}
	}
	return true
}

// dirRefusal and nameRefusal are the refusals of a scope kept out of
// memory, for the interfaces that read for a program (recall, mcp
// --read-only): a directory opted out, a project's name that stands for
// one (projectKeptOut; the transverse pool is no project's). The name's
// says no reason: a path of the exclusions is nothing the caller gave.
func dirRefusal(cfg config.Config, res *project.Resolver, dir string) error {
	if out, why := res.OptedOut(dir, cfg.Privacy.ExcludePaths); out {
		return &output.Error{Code: output.Blocked, Message: fmt.Sprintf("%s is excluded from memory (%s): not searched", dir, why)}
	}
	return nil
}

func nameRefusal(d paths.Dirs, cfg config.Config, res *project.Resolver, name string) error {
	if isPool(cfg, name) {
		return nil
	}
	if out, why := projectKeptOut(d, cfg, res, name); out {
		msg := "project " + safeProject(name) + " is excluded from memory on this PC: not searched"
		if strings.HasPrefix(why, retain.RecordUnreadable) {
			msg = "project " + safeProject(name) + " cannot be checked against this PC's exclusions (its record of projects cannot be read): not searched"
		}
		return &output.Error{Code: output.Blocked, Message: msg}
	}
	return nil
}

// newRecallEnv is the prompt path's environment for `recall`: what
// searchPrompt reads, and nothing that writes (no live-session record, no
// session store, no journal; its telemetry discards). cwd "" is the
// current directory; named: name is the project, not cwd's. A scope kept
// out of memory is refused before anything is searched.
func newRecallEnv(ctx context.Context, cwd, name string, named bool) (*hookEnv, error) {
	cfg, sec, err := loadServerConfig()
	if err != nil {
		return nil, err
	}
	if !cfg.Components.Read {
		return nil, &output.Error{Code: output.NeedsUser, Message: "components.read is off in config.toml: recall is turned off on this machine"}
	}
	d, home, err := machine()
	if err != nil {
		return nil, err
	}
	if cwd == "" {
		if cwd, err = os.Getwd(); err != nil {
			return nil, blocked(err)
		}
	}
	h := &hookEnv{ctx: ctx, adapter: harness.FromContext(ctx), dirs: d, home: home, cfg: cfg, sec: sec,
		resolver: resolverFor(home, cfg), cwd: cwd, tw: telemetry.Discard()}
	if named {
		// Read under the name an alias folds it into: refused when that
		// one, or the name as written, is kept out (a fold opens nothing).
		h.project = canonicalProject(cfg, name)
		for _, p := range []string{name, h.project} {
			if err := nameRefusal(d, cfg, h.resolver, p); err != nil {
				return nil, err
			}
		}
		h.linked = linkedProjects(d, cfg, h.resolver, "", h.project)
	} else {
		if err := dirRefusal(cfg, h.resolver, cwd); err != nil {
			return nil, err
		}
		h.project = h.resolver.Project(cwd)
		// The project an alias folds the directory's into is read: judged
		// by its name, as one asked for.
		if h.project != project.New(home, cfg.Projects.Transverse).Project(cwd) {
			if err := nameRefusal(d, cfg, h.resolver, h.project); err != nil {
				return nil, err
			}
		}
		h.linked = linkedProjects(d, cfg, h.resolver, cwd, h.project)
	}
	if h.client, err = hindsight.New(cfg.Server.URL, sec.APIKey, 30*time.Second); err != nil {
		return nil, blocked(err)
	}
	return h, nil
}
