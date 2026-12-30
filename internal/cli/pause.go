package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/session"
)

type pauseResult struct {
	Paused  bool   `json:"paused"`
	Session string `json:"session,omitempty"`
	Path    string `json:"path,omitempty"` // --project: the excluded directory
	Changed bool   `json:"changed"`
	Planned bool   `json:"planned,omitempty"` // --plan: nothing written
	// StillExcluded: after resume --project, why the directory is still
	// not recorded (another entry, a parent path, .backsight.toml).
	StillExcluded string `json:"still_excluded,omitempty"`
	// Folded: with --project, the projects folded into this one, which
	// stop and start with it.
	Folded []string `json:"folded,omitempty"`
}

// newPauseCmd is `pause [--project]` and `resume [--project]` (SPEC §13
// opt-out, decision 0056): a session flag every writer reads, or a project
// path in privacy.exclude_paths.
func newPauseCmd(e *env, pause bool) *cobra.Command {
	var sid string
	var proj, plan bool
	name, short := "resume", "Let memory record this session (or project) again"
	if pause {
		name, short = "pause", "Stop memory from recording this session (or, with --project, this project)"
	}
	cmd := &cobra.Command{
		Use:   name + " [--project]",
		Short: short,
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			res := pauseResult{Paused: pause}
			if plan && !proj {
				return &output.Error{Code: output.Usage, Message: "--plan goes with --project (a session pause changes no configuration)"}
			}
			if proj {
				cwd, _ := os.Getwd()
				cfgPath := d.ConfigFile()
				raw, sha, err := fsutil.ReadHashed(cfgPath)
				if err != nil {
					return blocked(err)
				}
				if sha == fsutil.Absent {
					// Writing one here would make server install refuse its
					// own settings later.
					return &output.Error{Code: output.Usage, Message: "no config.toml: backsight is not set up, so nothing records yet"}
				}
				cfg, err := config.Load(cfgPath, d, home)
				if err != nil {
					return &output.Error{Code: output.Usage, Message: err.Error()}
				}
				res.Path = resolverFor(home, cfg).Root(cwd)
				// Compared in one spelling: Windows may give the home or the
				// working directory in 8.3 form (C:\Users\RUNNER~1).
				if rel, err := filepath.Rel(fsutil.Normal(res.Path), fsutil.Normal(home)); err == nil && !strings.HasPrefix(rel, "..") {
					// Outside a repository the project is the directory: in the
					// home directory (or above) it would stop all recording.
					return &output.Error{Code: output.Usage, Message: res.Path + " holds your home directory: pausing it would stop memory everywhere. Run it inside the project's directory, or pause this session with backsight pause"}
				}
				paths := slices.Clone(cfg.Privacy.ExcludePaths)
				same := func(p string) bool { return fsutil.SamePath(p, res.Path) }
				has := slices.ContainsFunc(paths, same)
				switch {
				case pause && !has:
					paths = append(paths, res.Path)
					res.Changed = true
				case !pause && has:
					paths = slices.DeleteFunc(paths, same)
					res.Changed = true
				}
				if res.Changed {
					out, err := config.SetExcludePaths(raw, paths)
					if err != nil {
						return &output.Error{Code: output.Usage, Message: err.Error()}
					}
					if _, err := config.Parse(out, cfgPath, d, home); err != nil {
						return &output.Error{Code: output.Usage, Message: "the edited config would not load: " + err.Error()}
					}
					res.Planned = plan
					if !plan {
						if err := fsutil.ReplaceIfUnchanged(cfgPath, out, 0o600, sha); err != nil {
							return blocked(err)
						}
					}
				}
				// The real state, as the writers will decide it: removing
				// this entry does not lift another one.
				if out, why := resolverFor(home, cfg).OptedOut(cwd, paths); !pause && out {
					res.StillExcluded = why
				}
				own := project.New(home, cfg.Projects.Transverse).Project(cwd)
				for from, into := range cfg.Projects.Aliases {
					if into == own {
						res.Folded = append(res.Folded, from)
					}
				}
				slices.Sort(res.Folded)
				return e.emit(name, res, func() string { return pauseText(res) + foldedPauseText(res) })
			}
			if sid == "" {
				sid = shellSessionHere()
			}
			if sid == "" {
				return &output.Error{Code: output.Usage, Message: noShellSession(os.Getenv)}
			}
			if !session.ValidID(sid) {
				return &output.Error{Code: output.Usage, Message: "invalid session id " + sid}
			}
			res.Session = sid
			store := session.Store{Dir: d.SessionsDir(), Locks: d.LocksDir(), Retry: time.Second}
			err = store.Update(sid, func(st *session.State) error {
				res.Changed = st.SetPaused(pause, pauseStart(*st, pause, now()))
				return nil
			})
			if err != nil {
				return blocked(err)
			}
			return e.emit(name, res, func() string { return pauseText(res) })
		},
	}
	cmd.Flags().StringVar(&sid, "session", "", "session id (default: $BACKSIGHT_SESSION, else Codex's $CODEX_SESSION_ID)")
	cmd.Flags().BoolVar(&proj, "project", false, "the whole project: add (pause) or remove (resume) its directory in privacy.exclude_paths")
	cmd.Flags().BoolVar(&plan, "plan", false, "with --project: show the config change without writing it")
	return cmd
}

func pauseText(r pauseResult) string {
	state := map[bool]string{true: "paused", false: "recording"}[r.Paused]
	// The state's emoji leads, as in the session banner; a plan changes
	// nothing and carries none.
	emoji := map[bool]string{true: instructions.EmojiNotRecorded, false: instructions.EmojiOn}[r.Paused]
	already := "already "
	if r.StillExcluded != "" {
		state, emoji, already = "still not recorded: "+r.StillExcluded, instructions.EmojiNotRecorded, ""
	}
	switch {
	case r.Planned:
		return fmt.Sprintf("project %s: would be %s (privacy.exclude_paths change not written: --plan)\n", r.Path, map[bool]string{true: "paused", false: "recording"}[r.Paused])
	case r.Path != "" && r.Changed:
		return fmt.Sprintf("%s project %s: %s (privacy.exclude_paths updated)\n", emoji, r.Path, state)
	case r.Path != "":
		return fmt.Sprintf("%s project %s: %s%s\n", emoji, r.Path, already, state)
	case r.Changed:
		return fmt.Sprintf("%s session %s: %s\n", emoji, r.Session, state)
	}
	return fmt.Sprintf("%s session %s: already %s\n", emoji, r.Session, state)
}

// foldedPauseText says that the projects folded into this one follow it.
func foldedPauseText(r pauseResult) string {
	if len(r.Folded) == 0 {
		return ""
	}
	names := make([]string, len(r.Folded))
	for i, p := range r.Folded {
		names[i] = safeProject(p)
	}
	return "the projects folded into it (projects.aliases) follow it: " + strings.Join(names, ", ") + "\n"
}

// pauseStart is where a pause's stretch begins: at the prompt that asked
// for it ("don't record this: …" is itself private) when that prompt is
// recent, with a margin for the transcript's own timestamp; else now. A
// resume ends the stretch now.
func pauseStart(st session.State, pause bool, at time.Time) time.Time {
	if pause && !st.LastPromptAt.IsZero() && at.Sub(st.LastPromptAt) < 30*time.Minute {
		return st.LastPromptAt.Add(-5 * time.Second)
	}
	return at
}

// noShellSession says why pause found no session in this shell, and what
// to do. Claude Code started from a Codex shell inherits CODEX_SESSION_ID,
// which is not this shell's session: without Claude Code's own (backsight
// not wired there), the Codex one is only taken when named. A Mistral Vibe
// shell sets no session variable at all — its constant VIBE_SESSION=1
// marker carries no id (0104 D4) — so the message says so and names where
// the id is found: `backsight why --json` always carries the session field
// (its text output omits the id when the session injected nothing, and in
// a shell that named none it falls back to the latest session — the
// message says both; making the text output always lead with the id is a
// shared change, pending author sign-off, 0104's block-7 notes).
func noShellSession(getenv func(string) string) string {
	if getenv("CLAUDE_CODE_SESSION_ID") != "" && session.ValidID(getenv("CODEX_SESSION_ID")) {
		return "no session: this shell runs in Claude Code, which named no backsight session (is backsight wired in Claude Code?); " +
			"to pause the Codex session Claude Code was started from, give --session " + getenv("CODEX_SESSION_ID")
	}
	if getenv("VIBE_SESSION") == "1" {
		return "no session: this shell runs in Mistral Vibe, which sets no session variable; " +
			"give --session <id> — `backsight why --json` prints it (field \"session\", the latest session's when the shell named none)"
	}
	return "no session: run it inside a Claude Code, Codex or Mistral Vibe session (backsight's pause skill), or give --session <id>"
}
