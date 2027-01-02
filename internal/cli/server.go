package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/supervise"
	"github.com/Barben360/backsight/internal/target"
	"github.com/Barben360/backsight/internal/termstyle"
)

// Seams replaced by tests.
var (
	composeRunner server.Runner = server.DockerRunner{}
	healthPoll                  = 2 * time.Second
	healthTimeout               = 10 * time.Minute // first start downloads models
)

func composeFor(cfg config.Config) server.Compose {
	return server.Compose{Dir: cfg.Server.ComposeDir, Runner: composeRunner, Project: cfg.Server.Project}
}

// nativeSys runs the native runtime's systemctl, journalctl and
// systemd-run (Windows: schtasks); nativeTools its own programs;
// nativeAsk asks the Windows supervisor's pipe; nativeDetach starts the
// Windows supervisor under conhost (nil: the real start). Tests replace
// them.
var (
	nativeSys    server.SysRunner  = execSys{}
	nativeTools  server.ToolRunner = execTools{}
	nativeAsk                      = supervise.Ask
	nativeDetach func(args ...string) error
)

// execTools runs a native tool with exactly the environment it is given
// (nothing inherited) and, when ownGroup, in its own process group.
type execTools struct{ ownGroup bool }

// InOwnGroup is t with its children in their own process group.
func (t execTools) InOwnGroup() server.ToolRunner { t.ownGroup = true; return t }

// unitDirTimeout bounds the user manager's answer when a native runtime
// is built; tests shorten it.
var unitDirTimeout = 5 * time.Second

// toolStderr is how much of a failed tool's stderr its error keeps.
const toolStderr = 4096

func (t execTools) Run(ctx context.Context, env []string, stdin io.Reader, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = append([]string{}, env...) // never nil: nil inherits ours
	cmd.Stdin = stdin
	if t.ownGroup {
		server.OwnGroup(cmd)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		tail := stderr.Bytes()
		if len(tail) > toolStderr {
			tail = tail[len(tail)-toolStderr:]
		}
		if t := strings.TrimSpace(string(tail)); t != "" {
			err = fmt.Errorf("%w: %s", err, t)
		}
	}
	return out, err
}

// RunStep runs a Windows transient step in job (server.RunInJob): the
// step's own Job Object, not a process group, holds what it starts.
func (execTools) RunStep(ctx context.Context, job *supervise.Job, env []string, stdin io.Reader, out *os.File, path string, args ...string) ([]byte, error) {
	return server.RunInJob(ctx, job, env, stdin, out, path, args...)
}

var _ server.StepRunner = execTools{}

// runtimeWith is the server runtime of cfg (decisions 0070, 0078): Docker
// Compose, or the native runtime's two systemd user units. ownGroup runs
// its children in their own process group: a Ctrl-C at the terminal must
// not kill a rollback's docker or tool. Tests replace it.
var runtimeWith = func(cfg config.Config, ownGroup bool) server.Runtime {
	if cfg.RuntimeKind() == "native" {
		d, home, err := machine()
		n := server.Native{Cfg: cfg, Dirs: d, Sys: nativeSys, Tools: nativeTools, Ask: nativeAsk, Detach: nativeDetach, Proc: nativeProc, Err: err, Note: printNote}
		if err == nil {
			// A user manager that never answers must not hang the command.
			ctx, cancel := context.WithTimeout(context.Background(), unitDirTimeout)
			n.UnitDir, n.Env = unitDirAndEnv(ctx, home)
			n.UserHome = home
			cancel()
		}
		if t, ok := nativeTools.(interface{ InOwnGroup() server.ToolRunner }); ok && ownGroup {
			n.Tools = t.InOwnGroup()
		}
		if s, ok := nativeSys.(interface{ InOwnGroup() server.SysRunner }); ok && ownGroup {
			n.Sys = s.InOwnGroup()
		}
		return n
	}
	c := composeFor(cfg)
	if r, ok := c.Runner.(interface{ InOwnGroup() server.Runner }); ok && ownGroup {
		c.Runner = r.InOwnGroup()
	}
	return server.Docker{Compose: c, Cfg: cfg}
}

// printNote prints what the runtime tells the user beside a command's
// result (server.NoLogonNote) on stderr: JSON output stays on stdout.
// noteOut is where notes printed beside a result go: stderr, and during a
// scheduled job on Windows its log too (jobLogged).
var noteOut io.Writer = os.Stderr

var printNote = func(s string) { fmt.Fprintln(noteOut, "note: "+s) }

// runtimeFor is the server runtime of cfg.
func runtimeFor(cfg config.Config) server.Runtime { return runtimeWith(cfg, false) }

// ownProject refuses, exit 20 and before anything changes, a server
// another backsight install runs under the same server.project: a Docker
// Compose project whose containers another install created (issue #144),
// native units, a scheduled task or a supervisor another install's
// directory runs (issue #158). A second home without server.project would
// otherwise recreate, stop or remove the machine's main server.
func ownProject(ctx context.Context, rt server.Runtime) error {
	o, ok := rt.(interface{ CheckOwner(context.Context) error })
	if !ok {
		return nil
	}
	if err := o.CheckOwner(ctx); err != nil {
		return &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	return nil
}

func blocked(err error) error {
	var oe *output.Error
	if errors.As(err, &oe) {
		return err
	}
	var fe *server.ForeignNativeError // read before anything changed (Deployed)
	if errors.As(err, &fe) {
		return &output.Error{Code: output.Blocked, Message: "nothing was changed: " + err.Error()}
	}
	return &output.Error{Code: output.Blocked, Message: err.Error()}
}

// waitHealthy polls /health until it answers or healthTimeout passes, and
// fails early with the last log lines when the hindsight container exits or
// restarts (a crash loop has no health to wait for).
func waitHealthy(ctx context.Context, rt server.Runtime, cfg config.Config, sec config.Secrets) (hindsight.Version, error) {
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 5*time.Second)
	if err != nil {
		return hindsight.Version{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	for {
		if _, err := cl.Health(ctx); err == nil {
			return cl.Version(ctx)
		}
		if list, err := rt.Status(ctx); err == nil {
			for _, ct := range list {
				if ct.Service == "hindsight" && (ct.State == "exited" || ct.State == "restarting" || ct.State == "dead") {
					logs, _ := rt.Logs(ctx, "hindsight", 20)
					what := "the hindsight container"
					if n, ok := rt.(server.Native); ok {
						what = n.ServerName()
					}
					return hindsight.Version{}, fmt.Errorf("%s is %s; last log lines:\n%s", what, ct.State, strings.TrimSpace(logs))
				}
			}
		}
		select {
		case <-ctx.Done():
			logs := "docker compose logs"
			if n, ok := rt.(server.Native); ok {
				logs = n.LogsHint()
			}
			return hindsight.Version{}, fmt.Errorf("the server did not report health at %s within %s: check backsight server status and %s", cfg.Server.URL, healthTimeout, logs)
		case <-time.After(healthPoll):
		}
	}
}

type step struct {
	Name   string `json:"name"`
	Status string `json:"status"` // done | skipped | planned
	Detail string `json:"detail,omitempty"`
}

type installResult struct {
	Steps    []step   `json:"steps"`
	Declined bool     `json:"declined,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	URL      string   `json:"url,omitempty"`
	UI       string   `json:"ui,omitempty"`
	Version  string   `json:"version,omitempty"`
	native   bool     // the native runtime: no web UI
}

// noUI is how a native install's summaries name the UI it has not.
const noUI = "no web UI on the native runtime"

// stepLine is one streamed step; st colors its status word.
func stepLine(st termstyle.Style, s step) string {
	line := statusCell(st, s.Status, 8) + " " + s.Name
	if s.Detail != "" {
		line += ": " + s.Detail
	}
	return line + "\n"
}

// installSummary is what text mode prints after the streamed steps.
func installSummary(st termstyle.Style, r installResult) string {
	var b strings.Builder
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "%s  %s\n", st.Paint(termstyle.Warn, "warning"), w)
	}
	ui := "UI " + r.UI
	if r.native {
		ui = noUI
	}
	if r.Version != "" {
		fmt.Fprintf(&b, "\nHindsight %s healthy at %s (%s)\n", r.Version, r.URL, ui)
	}
	return b.String()
}

// uiURL is the control plane address on the interface it is bound to.
func uiURL(cfg config.Config) string {
	host := "127.0.0.1"
	if cfg.Network.Exposure == "private" {
		host = cfg.Network.BindIP
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Server.UIPort))
}

// configFromFlags validates the config install would write, without writing it.
func configFromFlags(f installFlags, d paths.Dirs, home string) (config.Config, error) {
	tmp, err := os.MkdirTemp("", "backsight-plan-")
	if err != nil {
		return config.Config{}, blocked(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	p := filepath.Join(tmp, "config.toml")
	if err := os.WriteFile(p, initialConfig(f), 0o600); err != nil {
		return config.Config{}, blocked(err)
	}
	cfg, err := config.Load(p, d, home)
	if err != nil {
		return cfg, &output.Error{Code: output.Usage, Message: err.Error()}
	}
	return cfg, nil
}

type installFlags struct {
	apiPort, uiPort       int
	provider, model, base string
	modelSet, baseSet     bool   // an explicit empty override differs from an omitted flag
	project               string // "" or "backsight": the default
	plan                  bool
}

// normalizedInstallLLM returns the native triple install would write. The
// setup answer id stays in f.provider for SSH and printed setup commands.
func normalizedInstallLLM(f installFlags) (provider, model, base string) {
	provider, model, base = setup.NormalizeProvider(f.provider, f.model, f.base)
	if f.modelSet {
		model = f.model
	}
	if f.baseSet {
		base = f.base
	}
	return provider, model, base
}

// initialConfig is the config.toml server install writes when none exists.
func initialConfig(f installFlags) []byte {
	var b strings.Builder
	b.WriteString("# Written by backsight server install.\nschema_version = 1\n\n[server]\n")
	fmt.Fprintf(&b, "url = \"http://127.0.0.1:%d\"\nui_port = %d\n", f.apiPort, f.uiPort)
	// Written out: a config.toml without it means the legacy bank.
	fmt.Fprintf(&b, "bank = %s\n", strconv.Quote(config.DefaultBank))
	if f.project != "" && f.project != "backsight" {
		fmt.Fprintf(&b, "project = %s\n", strconv.Quote(f.project))
	}
	provider, model, base := normalizedInstallLLM(f)
	if provider != "" || model != "" || base != "" {
		b.WriteString("\n[llm]\n")
		if provider != "" {
			fmt.Fprintf(&b, "provider = %s\n", strconv.Quote(provider))
		}
		if model != "" {
			fmt.Fprintf(&b, "model = %s\n", strconv.Quote(model))
		}
		if base != "" {
			fmt.Fprintf(&b, "base_url = %s\n", strconv.Quote(base))
		}
	}
	return []byte(b.String())
}

// conflicts lists flags that disagree with an existing config.
func conflicts(cmd *cobra.Command, cfg config.Config, f installFlags) []string {
	var out []string
	if cmd.Flags().Changed("api-port") {
		if p, _ := cfg.APIPort(); p != f.apiPort {
			out = append(out, fmt.Sprintf("server.url has port %d, --api-port says %d", p, f.apiPort))
		}
	}
	if cmd.Flags().Changed("ui-port") && cfg.Server.UIPort != f.uiPort {
		out = append(out, fmt.Sprintf("server.ui_port is %d, --ui-port says %d", cfg.Server.UIPort, f.uiPort))
	}
	f.modelSet = f.modelSet || cmd.Flags().Changed("model")
	f.baseSet = f.baseSet || cmd.Flags().Changed("base-url")
	provider, model, base := normalizedInstallLLM(f)
	providerChanged := cmd.Flags().Changed("provider")
	for _, field := range []struct {
		flag, current, wanted string
	}{
		{flag: "provider", current: cfg.LLM.Provider, wanted: provider},
		{flag: "model", current: cfg.LLM.Model, wanted: model},
		{flag: "base-url", current: cfg.LLM.BaseURL, wanted: base},
	} {
		changed := cmd.Flags().Changed(field.flag)
		if (!changed && !providerChanged) || field.current == field.wanted {
			continue
		}
		if changed {
			out = append(out, fmt.Sprintf("llm %s is %q, --%s says %q", field.flag, field.current, field.flag, field.wanted))
		} else {
			out = append(out, fmt.Sprintf("llm %s is %q, --provider %s implies %q", field.flag, field.current, f.provider, field.wanted))
		}
	}
	return out
}

// directInstallResume preserves the selected native scope when the Preview
// acknowledgment is the missing answer; following it cannot install a different
// model merely because a preset default changed.
func directInstallResume(f installFlags) string {
	parts := []string{"backsight", "server", "install", "--api-port", strconv.Itoa(f.apiPort), "--ui-port", strconv.Itoa(f.uiPort)}
	for _, flag := range []struct {
		name, value string
		set         bool
	}{{"provider", f.provider, f.provider != ""}, {"model", f.model, f.modelSet || f.model != ""}, {"base-url", f.base, f.baseSet || f.base != ""}, {"project", f.project, f.project != ""}} {
		if flag.set {
			parts = append(parts, "--"+flag.name, resumeWord(flag.value))
		}
	}
	return strings.Join(append(parts, "--answer", "ack_preview=yes"), " ")
}

// sshFlags are server install's flags for another machine: without
// --ssh they mean nothing. Direct install accepts only answer ack_preview.
var sshFlags = []string{"private", "source", "llm-key-from-env", "llm-key-from-file", "answer", "non-interactive", "config-dir", "codex-home", "vibe-home"}

func newServerInstallCmd(e *env) *cobra.Command {
	var f installFlags
	var sf sshInstallFlags
	var printOnly bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and start the local Hindsight server (idempotent), or with --ssh one on another machine",
		Long: "--ssh user@host installs the memory server on that machine over the system ssh, with your keys and known_hosts, " +
			"and joins it from this PC; it works from a client too. The LLM key goes from --llm-key-from-env, --llm-key-from-file " +
			"or a hidden prompt to the host on the stdin of secret set; the connection token comes back over ssh and is never shown. " +
			"Every step can run again: a rerun goes on from where a run stopped. --print-commands prints those steps for a host you have no ssh access to, and runs nothing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			f.modelSet = cmd.Flags().Changed("model")
			f.baseSet = cmd.Flags().Changed("base-url")
			if printOnly {
				sf.install, sf.plan, sf.changed = f, f.plan, cmd.Flags().Changed
				res, err := printCommands(sf, buildinfo.Version)
				if err != nil {
					return err
				}
				return e.emit("server install", res, func() string { return printedCommandsText(res) })
			}
			if cmd.Flags().Changed("ssh") {
				sf.install, sf.plan, sf.changed = f, f.plan, cmd.Flags().Changed
				res, err := runSSHInstall(cmd.Context(), e, sf)
				if len(res.Steps) == 0 {
					return err
				}
				return e.report("server install", res, func() string { return sshInstallText(termstyle.StyleOf(e.stdout), res) }, err)
			}
			for _, fl := range sshFlags {
				if fl != "answer" && cmd.Flags().Changed(fl) {
					return &output.Error{Code: output.Usage, Message: "--" + fl + " goes with --ssh user@host (it installs the server on another machine) or --print-commands"}
				}
			}
			directAnswers, err := parseAnswers(sf.answers, "")
			if err != nil {
				return err
			}
			for k, v := range directAnswers {
				if k != "ack_preview" {
					return &output.Error{Code: output.Usage, Message: "--answer " + k + " goes with --ssh user@host or --print-commands; direct install takes only ack_preview"}
				}
				if v != "yes" && v != "no" {
					return &output.Error{Code: output.Usage, Message: "answer ack_preview=" + v + ": want yes or no"}
				}
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			var res installResult
			rotated := false // the server's API key, with its consent scope
			// Text mode shows each step as it completes; JSON gets them all at the end.
			add := func(name, status, detail string) {
				st := step{name, status, detail}
				res.Steps = append(res.Steps, st)
				if !e.json {
					fmt.Fprint(e.stdout, stepLine(termstyle.StyleOf(e.stdout), st))
				}
			}

			// The Preview acknowledgment precedes every home write. Read the
			// existing config, or parse the would-be config in a temporary
			// directory, so a refusal leaves no config, secrets or state behind.
			previewCfg, loadErr := config.Load(d.ConfigFile(), d, home)
			switch {
			case loadErr == nil:
				if c := conflicts(cmd, previewCfg, f); len(c) > 0 {
					return &output.Error{Code: output.Usage, Message: "config " + d.ConfigFile() + " already exists and differs: " + strings.Join(c, "; ")}
				}
			case errors.Is(loadErr, fs.ErrNotExist):
				if previewCfg, loadErr = configFromFlags(f, d, home); loadErr != nil {
					return loadErr
				}
			default:
				return blocked(loadErr)
			}
			if err := requireLocal(previewCfg, "server install"); err != nil {
				return err
			}
			existingSecrets, secretErr := config.LoadSecrets(d.SecretsFile())
			if secretErr != nil && !errors.Is(secretErr, fs.ErrNotExist) {
				return blocked(secretErr)
			}
			if existingSecrets.PendingConsentRotation != nil {
				if f.plan {
					return pendingConsentError(existingSecrets.PendingConsentRotation)
				}
				recovered, recoveryErr := recoverPendingCommand(cmd.Context(), d, home, "backsight server install")
				if recoveryErr != nil {
					return recoveryErr
				}
				if recovered {
					return &output.Error{Code: output.RolledBack, Resume: "backsight server install",
						Message: consentRecovered(d, home, "; install changed nothing else")}
				}
			}
			var installConsent *consentpkg.Record
			if config.IsMistral5Model(previewCfg.LLM.Model) {
				rec, err := setup.Load(d.SetupFile())
				if err != nil {
					return blocked(err)
				}
				st, err := state.Load(d.StateFile())
				if err != nil {
					return blocked(err)
				}
				_, confirmed, currentScope, hostID, err := previewScopeForState(previewCfg, rec, &st)
				if err != nil {
					return blocked(err)
				}
				if confirmed && currentScope != nil {
					scope := *currentScope
					scope.Acknowledged = true
					installConsent = &scope
				}
				answer, answered := directAnswers["ack_preview"]
				ack := setup.PreviewQuestion(false)
				if answered && answer == "no" {
					res.Declined = true
					add("ack_preview", "skipped", "declined; nothing changed")
					return e.emit("server install", res, func() string { return installSummary(termstyle.StyleOf(e.stdout), res) })
				}
				accept := func() error {
					scope, err := confirmPreviewScope(d, "server install", previewCfg, rec, hostID, "")
					if err == nil {
						installConsent = &scope
					}
					return err
				}
				interactive := !e.json && stdinIsTerminal() && stdoutIsTerminal()
				switch {
				case f.plan:
					detail := "ask: " + ack.Prompt
					if confirmed && !answered || answered && answer == "yes" {
						detail = "the selected Preview scope is acknowledged; plan mode writes nothing"
					}
					add("ack_preview", "planned", detail)
				case confirmed && !answered:
					add("ack_preview", "skipped", "the same Preview scope is already acknowledged")
				case answered:
					if err := accept(); err != nil {
						return blocked(err)
					}
					add("ack_preview", "done", "Public Preview terms accepted for this scope")
				case interactive:
					fmt.Fprintf(e.stdout, "\n%s\n", ack.Prompt)
					if !confirm(e, "Accept? [y/N] ") {
						res.Declined = true
						add("ack_preview", "skipped", "declined; nothing changed")
						return e.emit("server install", res, func() string { return installSummary(termstyle.StyleOf(e.stdout), res) })
					}
					if err := accept(); err != nil {
						return blocked(err)
					}
					add("ack_preview", "done", "Public Preview terms accepted for this scope")
				default:
					return &output.Error{Code: output.NeedsUser, Questions: []setup.Question{ack}, Resume: directInstallResume(f),
						Message: "Mistral Public Preview needs acknowledgment before anything changes: nothing was changed; rerun with --answer ack_preview=yes"}
				}
			}
			if !f.plan && existingSecrets.APIKey != "" && config.RequiredSecrets(previewCfg)["llm_api_key"] {
				if existingSecrets.LLMAPIKey == "" {
					return needSecrets([]string{"llm_api_key"}, "backsight server install")
				}
				rec, err := setup.Load(d.SetupFile())
				if err != nil {
					return blocked(err)
				}
				answerID, _ := setup.IdentityForConfig(previewCfg.LLM)
				if rec != nil && rec.LLMKey != nil && !rec.LLMKeyConfirmed(answerID, previewCfg.LLM.BaseURL) {
					return needLLMKeyConfirmation("backsight server install")
				}
			}
			if !f.plan {
				if err := rotateDirectInstallConsent(cmd.Context(), d, home, previewCfg, installConsent); err != nil {
					return err
				}
				sec, err := config.LoadSecrets(d.SecretsFile())
				rotated = err == nil && existingSecrets.APIKey != "" && sec.APIKey != existingSecrets.APIKey
			}

			// 1. Config.
			cfg, err := config.Load(d.ConfigFile(), d, home)
			switch {
			case errors.Is(err, fs.ErrNotExist) && f.plan:
				if cfg, err = configFromFlags(f, d, home); err != nil {
					return err
				}
				add("config", "planned", "would write "+d.ConfigFile())
			case errors.Is(err, fs.ErrNotExist):
				if err := fsutil.MkdirPrivate(d.Config); err != nil {
					return blocked(err)
				}
				if err := fsutil.ReplaceIfUnchanged(d.ConfigFile(), initialConfig(f), 0o600, fsutil.Absent); err != nil {
					return blocked(err)
				}
				if cfg, err = config.Load(d.ConfigFile(), d, home); err != nil {
					_ = os.Remove(d.ConfigFile())
					return &output.Error{Code: output.Usage, Message: err.Error()}
				}
				add("config", "done", "written to "+d.ConfigFile())
			case err != nil:
				return blocked(err)
			default:
				if c := conflicts(cmd, cfg, f); len(c) > 0 {
					return &output.Error{Code: output.Usage, Message: "config " + d.ConfigFile() + " already exists and differs: " + strings.Join(c, "; ")}
				}
				add("config", map[bool]string{true: "planned", false: "skipped"}[f.plan], "keep "+d.ConfigFile())
			}
			if err := requireLocal(cfg, "server install"); err != nil {
				return err
			}
			rt := runtimeFor(cfg)
			if n, ok := rt.(server.Native); ok {
				// An install is where the native database is created (ruling
				// R35): server start, backup and the rest refuse a missing one.
				n.MayCreate = true
				rt, res.native = n, true
			}
			if err := pinGuard(cfg, rt); err != nil {
				return err
			}
			if !f.plan && config.RequiredSecrets(cfg)["llm_api_key"] {
				rec, err := setup.Load(d.SetupFile())
				if err != nil {
					return blocked(err)
				}
				answerID, _ := setup.IdentityForConfig(cfg.LLM)
				if rec != nil && rec.LLMKey != nil && !rec.LLMKeyConfirmed(answerID, cfg.LLM.BaseURL) {
					return needLLMKeyConfirmation("backsight server install")
				}
			}

			kept, err := server.KeptSecretsIn(keptEnv(rt))
			if err != nil {
				return blocked(err)
			}
			if f.plan {
				prev, err := config.LoadSecrets(d.SecretsFile())
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return blocked(err)
				}
				adopted := adoptKept(&prev, kept)
				gen := config.GenerateMissing(&prev)
				var plans []string
				if len(adopted) > 0 {
					plans = append(plans, "would adopt "+strings.Join(adopted, ", ")+" from the kept "+keptEnv(rt))
				}
				if len(gen) > 0 {
					plans = append(plans, "would generate "+strings.Join(gen, ", "))
				}
				add("secrets", "planned", map[bool]string{true: strings.Join(plans, "; "), false: "all server keys present"}[len(plans) > 0])
				if req := config.RequiredSecrets(cfg); req["llm_api_key"] && prev.LLMAPIKey == "" {
					return needSecrets([]string{"llm_api_key"}, "backsight server install")
				}
				for _, s := range []string{"render", "pull", "start", "health", "bank", "server-id", "provider"} {
					add(s, "planned", "")
				}
				return e.emit("server install", res, func() string { return installSummary(termstyle.StyleOf(e.stdout), res) })
			}

			// One install, render or start at a time.
			unlock, err := serverLock(d, "server install")
			if err != nil {
				return err
			}
			defer unlock()
			if err := ownProject(cmd.Context(), runtimeFor(cfg)); err != nil {
				return err
			}

			// 2. Secrets: server keys generated, the LLM key is the user's. A
			// database volume keeps the password it was created with, so a
			// lost db_password cannot be regenerated against it. A kept
			// .env (uninstall --purge-local keeps the server) gives back the
			// keys secrets.toml lacks; a secrets.toml value always wins.
			ctx := cmd.Context()
			if prev, err := config.LoadSecrets(d.SecretsFile()); (err == nil || errors.Is(err, fs.ErrNotExist)) && prev.DBPassword == "" && !adoptable(kept, "db_password") {
				exists, err := rt.DataExists(ctx)
				if err != nil {
					return blocked(err)
				}
				if exists {
					return &output.Error{Code: output.Blocked, Message: rt.DataName() +
						" exists but neither secrets.toml nor " + keptEnv(rt) + " holds its db_password: restore the secrets.toml it was created with, " +
						"or set the password it was created with (backsight secret set db_password); last, if its memories may go, delete it (" +
						rt.DataRemoveCmd() + ") before installing again"}
				}
			}
			var made, adopted []string
			if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
				adopted = adoptKept(s, kept)
				made = config.GenerateMissing(s)
				return nil
			}); err != nil {
				return blocked(err)
			}
			var did []string
			if len(adopted) > 0 {
				did = append(did, "adopted "+strings.Join(adopted, ", ")+" from the kept "+keptEnv(rt))
			}
			if len(made) > 0 {
				did = append(did, "generated "+strings.Join(made, ", "))
			}
			if len(did) > 0 {
				add("secrets", "done", strings.Join(did, "; "))
			} else {
				add("secrets", "skipped", "all present")
			}
			sec, err := config.LoadSecrets(d.SecretsFile())
			if err != nil {
				return blocked(err)
			}

			// 3. Render.
			files, err := renderOn(rt, sec, "backsight server install")
			if err != nil {
				return err
			}
			ch, err := rt.Write(files)
			if err != nil {
				return blocked(err)
			}
			add("render", map[bool]string{true: "done", false: "skipped"}[ch.Compose || ch.Env], cfg.Server.ComposeDir)

			// 4-6. Pull, start, health. A failure from here keeps the steps
			// done in the envelope (text mode already printed them).
			fail := func(err error) error {
				return e.report("server install", res, func() string { return "" }, err)
			}
			res.Warnings = installWarnings(cfg)
			if rotated && cfg.Network.Exposure == "private" {
				res.Warnings = append(res.Warnings, othersRejoin)
			}
			if err := rt.FetchAll(ctx); err != nil {
				return fail(redacted(err, sec))
			}
			add("pull", "done", "")
			if res.native {
				// The db unit's ExecStartPre is the shim (server
				// native-check), which setup's client step installs only
				// after this one: without it the unit cannot start
				// (systemd's 203/EXEC). One that runs is the client's; one
				// missing or dangling is installed again.
				if shim := nativeShim(d); shimMissing(shim) {
					target, err := shimTarget(d.Data)
					if err == nil {
						err = installShim(target, shim)
					}
					if err != nil {
						return fail(blocked(fmt.Errorf("installing the shim the database unit runs (%s): %w", shim, err)))
					}
					add("shim", "done", shim+" → "+target)
				}
			}
			if err := rt.Start(ctx); err != nil {
				return fail(redacted(err, sec))
			}
			detail := "project " + cfg.Server.Project
			if n, ok := rt.(server.Native); ok {
				detail = n.Started()
			} else if _, err := os.Stat(filepath.Join(cfg.Server.ComposeDir, "compose.override.yaml")); err == nil {
				detail += ", with your compose.override.yaml"
			}
			add("start", "done", detail)
			v, err := waitHealthy(ctx, rt, cfg, sec)
			if err != nil {
				return fail(redacted(err, sec))
			}
			add("health", "done", "healthy")
			br, err := applyBank(cmd.Context(), d, cfg, sec, false)
			if err != nil {
				return fail(err)
			}
			add("bank", map[bool]string{true: "done", false: "skipped"}[br.Sent], strings.TrimSpace(bankText(br)))
			// After the bank step (it may rename a legacy bank). A failure is a
			// warning: the first connection token made writes the id.
			if status, detail := ensureServerID(cmd.Context(), cfg, sec); status == "warning" {
				res.Warnings = append(res.Warnings, "server id: "+detail+" (backsight server install again writes it; "+
					"so does the first connection token, from backsight server expose --private or backsight server token once the server is exposed)")
				add("server-id", "warning", detail)
			} else {
				add("server-id", status, detail)
			}
			pr, err := checkProvider(cmd.Context(), cfg, sec)
			if err != nil {
				return fail(err)
			}
			if config.RequiredSecrets(cfg)["llm_api_key"] {
				rec, err := setup.Load(d.SetupFile())
				if err != nil {
					return fail(blocked(err))
				}
				answerID, _ := setup.IdentityForConfig(cfg.LLM)
				if !rec.LLMKeyConfirmed(answerID, cfg.LLM.BaseURL) {
					if err := confirmLLMKeyScope(d, cfg, rec); err != nil {
						return fail(blocked(err))
					}
				}
			}
			if err := finalizeInstallConsent(d, cfg, sec); err != nil {
				return fail(err)
			}
			add("provider", "done", fmt.Sprintf("%s/%s extracted %d English fact(s)", cfg.LLM.DisplayProvider(), cfg.LLM.Model, pr.Facts))
			res.URL, res.Version = cfg.Server.URL, v.APIVersion
			if !res.native {
				res.UI = uiURL(cfg)
			}
			return e.emit("server install", res, func() string { return installSummary(termstyle.StyleOf(e.stdout), res) })
		},
	}
	cmd.Flags().IntVar(&f.apiPort, "api-port", 8888, "API port published on the host")
	cmd.Flags().IntVar(&f.uiPort, "ui-port", 9999, "control plane port published on the host")
	cmd.Flags().StringVar(&f.provider, "provider", "", "Hindsight LLM provider (default deepseek)")
	cmd.Flags().StringVar(&f.model, "model", "", "LLM model (default deepseek-flash)")
	cmd.Flags().StringVar(&f.base, "base-url", "", "LLM base URL for compatible endpoints")
	cmd.Flags().BoolVar(&f.plan, "plan", false, "list the steps without acting")
	cmd.Flags().StringVar(&sf.target, "ssh", "", "install the server on this machine instead ([user@]host, as ssh takes it) and join it from this PC")
	cmd.Flags().BoolVar(&printOnly, "print-commands", false, "print the commands that install the server on another machine by hand (a host you have no ssh access to), and run nothing")
	cmd.Flags().StringVar(&sf.private, "private", "", "with --ssh or --print-commands: open the server on this LAN or tailnet address of the host (--ssh default: the address ssh reached)")
	cmd.Flags().StringVar(&sf.source, "source", "", "with --ssh: read the release from this local release directory")
	cmd.Flags().StringVar(&sf.keyEnv, "llm-key-from-env", "", "with --ssh: read the host's LLM API key from this environment variable")
	cmd.Flags().StringVar(&sf.keyFile, "llm-key-from-file", "", "with --ssh: read the host's LLM API key from the first line of this file")
	cmd.Flags().StringArrayVar(&sf.answers, "answer", nil, "direct install: ack_preview=yes for Mistral Public Preview; with --ssh: consent=yes and setup answers; with --ssh or --print-commands: answers for the host or this PC (id=value, repeatable)")
	cmd.Flags().BoolVar(&sf.nonInteractive, "non-interactive", false, "with --ssh: never prompt: exit 10 when the consent, the key or another answer is missing")
	cmd.Flags().StringVar(&sf.configDir, "config-dir", "", "with --ssh: this PC's Claude Code directory (default: $CLAUDE_CONFIG_DIR, else ~/.claude)")
	cmd.Flags().StringVar(&sf.codexHome, "codex-home", "", "with --ssh: this PC's Codex home (default: $CODEX_HOME, else ~/.codex)")
	cmd.Flags().StringVar(&sf.vibeHome, "vibe-home", "", "with --ssh: this PC's Mistral Vibe home (default: $VIBE_HOME, else ~/.vibe)")
	return cmd
}

// ensureServerID gives the server its id (retain.EnsureServerID) and
// reports it as an install step: done (written now), unchanged (already
// there) or warning (the detail says why; the install goes on).
func ensureServerID(ctx context.Context, cfg config.Config, sec config.Secrets) (status, detail string) {
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 30*time.Second)
	if err == nil {
		var had, id string
		if had, err = retain.ReadServerID(ctx, cl, cfg.Server.Bank); err == nil {
			if id, err = retain.EnsureServerID(ctx, cl, cfg.Server.Bank); err == nil {
				if had != "" {
					return "unchanged", id
				}
				return "done", id
			}
		}
	}
	return "warning", redacted(err, sec).Error()
}

// keptEnv is the file the runtime keeps the server's keys in (Docker's
// .env, the native server.env), as messages name it.
func keptEnv(rt server.Runtime) string { return rt.SecretFiles()[0] }

// adoptable: kept holds a value for name that secrets.toml would take.
func adoptable(kept map[string]string, name string) bool {
	var s config.Secrets
	return kept[name] != "" && s.Set(name, kept[name]) == nil
}

// adoptKept sets each server key s lacks from kept (a kept .env), never
// one s holds, and returns the names it set, sorted. A value secrets.toml
// would refuse (a db_password outside its alphabet) is left out.
func adoptKept(s *config.Secrets, kept map[string]string) []string {
	var out []string
	for _, name := range []string{"api_key", "db_password", "ui_key"} {
		if s.Names()[name] || !adoptable(kept, name) {
			continue
		}
		_ = s.Set(name, kept[name])
		out = append(out, name)
	}
	return out
}

func newServerStartCmd(e *env) *cobra.Command {
	var plan, allowPreview bool
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Render if needed and start the local server",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server start"); err != nil {
				return err
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			if sec.PendingConsentRotation != nil {
				if plan {
					return pendingConsentError(sec.PendingConsentRotation)
				}
				recovered, recoveryErr := recoverPendingCommand(cmd.Context(), d, home, "backsight server start")
				if recoveryErr != nil {
					return recoveryErr
				}
				if recovered {
					res := map[string]any{"project": cfg.Server.Project, "recovered": true}
					return e.emit("server start", res, func() string {
						return "recovered the previous key, LLM configuration and consent record; the server is healthy on them again\n"
					})
				}
			}
			if err := requireConsentState(d, cfg, sec); err != nil {
				return err
			}
			// A restore that wrote its epoch but did not start the server
			// on its API key again is finished here, on the image its data
			// is for (a server upgrade's rollback put back the version
			// before, which this binary's pin would refuse): the marker
			// goes once the server is healthy on that key (issue 285).
			m, _ := state.ReadRestoreMarker(d)
			purgeStep := m != nil && m.Step == state.PurgeStep
			keyStep := m != nil && (m.Step == state.KeyStep || purgeStep)
			// Finishing a restore's purge is a new manual invocation: it never
			// inherits the earlier restore's Preview allowance. Check before
			// rendering, and again under the locks after the marker is read.
			checkPreviewResume := func() error {
				if plan || !purgeStep {
					return nil
				}
				_, err := requirePreviewBulk(d, cfg, allowPreview, "backsight server start")
				return err
			}
			if err := checkPreviewResume(); err != nil {
				return err
			}
			// The marker's image counts only when it is the one the server's
			// files deploy (what restore or its rollback rendered last);
			// anything else goes through the pin guard (issue 285 review
			// LOW-2).
			rt := runtimeFor(cfg)
			deployed, _ := rt.Deployed()
			if keyStep && m.Image != "" && m.Image == deployed {
				rt = rt.WithVersion(m.Image)
			} else if err := pinGuard(cfg, rt); err != nil {
				return err
			}
			files, err := renderOn(rt, sec, "backsight server start")
			if err != nil {
				return err
			}
			if plan {
				ch, err := rt.Diff(files)
				if err != nil {
					return blocked(err)
				}
				return e.emit("server start", map[string]any{"project": cfg.Server.Project, "plan": true, "compose_changed": ch.Compose, "env_changed": ch.Env},
					func() string {
						if n, ok := rt.(server.Native); ok {
							return renderText(nativeRender(renderResult{Dir: cfg.Server.ComposeDir, Changes: ch, Plan: true}, n)) + "would start " + n.Services() + "\n"
						}
						return renderText(renderResult{Dir: cfg.Server.ComposeDir, Changes: ch, Plan: true}) + "would run docker compose up\n"
					})
			}
			unlock, err := serverLockFor(d, "server start", keyStep)
			if err != nil {
				return err
			}
			defer unlock()
			if cfg, sec, err = loadServerConfig(); err != nil {
				return err
			}
			if err := requireConsentState(d, cfg, sec); err != nil {
				return err
			}
			if files, err = renderOn(rt, sec, "backsight server start"); err != nil {
				return err
			}
			if err := ownProject(cmd.Context(), rt); err != nil {
				return err
			}
			// A maintenance lock whose owner is dead (its PID gone, or reused
			// by a process started after the lock) is taken over: nothing
			// else removes it (issue 285). Only once the project is this
			// install's: a refused start changes nothing (issue #144).
			var notes []string
			if h := state.Inspect(d.MaintenanceLock()); h != nil && h.Stale && state.BreakStale(h) == nil {
				notes = append(notes, fmt.Sprintf("removed a maintenance lock left by %q (pid %d, since %s), whose process is gone",
					h.Owner.Command, h.Owner.PID, h.Owner.Since.Format(time.RFC3339)))
			}
			// The marker again, under the locks: what it says now decides
			// (a restore may have moved on since the first read).
			if m, _ = state.ReadRestoreMarker(d); m == nil || (m.Step != state.PurgeStep && m.Step != state.KeyStep) {
				if keyStep && m != nil {
					return refuseWhileBusy(d)
				}
				purgeStep, keyStep = false, false
			} else {
				purgeStep, keyStep = m.Step == state.PurgeStep, true
			}
			if purgeStep {
				if err := checkPreviewResume(); err != nil {
					return err
				}
				note, err := resumePurge(cmd.Context(), e, cfg, sec, rt, d, *m)
				if err != nil {
					return err
				}
				notes = append(notes, note)
			}
			if _, err := rt.Write(files); err != nil {
				return blocked(err)
			}
			if err := rt.Start(cmd.Context()); err != nil {
				return redacted(err, sec)
			}
			// The server is up (compose waited for it): a late-address
			// start that fails again later is tried at once, not after
			// the wait a streak of failed starts left (startLateServer).
			_ = os.Remove(filepath.Join(d.State, serverStartBackoff))
			if keyStep {
				if _, err := waitHealthy(cmd.Context(), rt, cfg, sec); err != nil {
					return redacted(fmt.Errorf("started, but not healthy on its API key (%w): the "+m.Command+" stays unfinished (%s)", err, d.RestoreMarker()), sec)
				}
				if err := state.ClearRestoreMarker(d); err != nil {
					return blocked(err)
				}
				notes = append(notes, "the "+m.Command+" of "+m.Archive+" is finished: the server runs on its API key again")
			}
			out := map[string]any{"project": cfg.Server.Project}
			if len(notes) > 0 {
				out["notes"] = notes
			}
			return e.emit("server start", out, func() string {
				text := "started\n"
				for _, n := range notes {
					text += "note: " + n + "\n"
				}
				return text
			})
		},
	}
	cmd.Flags().BoolVar(&plan, "plan", false, "show what would be rendered and started without doing it")
	cmd.Flags().BoolVar(&allowPreview, "allow-preview", false, "accept finishing a restore's purge step on the current acknowledged Mistral Public Preview scope")
	return cmd
}

func newServerStopCmd(e *env) *cobra.Command {
	var plan bool
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop the local server (containers and data are kept)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server stop"); err != nil {
				return err
			}
			rt := runtimeFor(cfg)
			text := func(plan bool, generic string) func() string {
				return func() string {
					if n, ok := rt.(server.Native); ok && n.StopText(plan) != "" {
						return n.StopText(plan)
					}
					return generic
				}
			}
			if plan {
				return e.emit("server stop", map[string]any{"project": cfg.Server.Project, "plan": true},
					text(true, "would stop the containers of project "+cfg.Server.Project+" (data kept)\n"))
			}
			d, _, err := machine()
			if err != nil {
				return err
			}
			unlock, err := serverLock(d, "server stop")
			if err != nil {
				return err
			}
			defer unlock()
			if err := ownProject(cmd.Context(), rt); err != nil {
				return err
			}
			stop := rt.Stop
			if n, ok := rt.(server.Native); ok {
				stop = n.StopOnPurpose // marked first: the SessionStart fallback leaves it down
			}
			if err := stop(cmd.Context()); err != nil {
				return redacted(err, sec)
			}
			return e.emit("server stop", map[string]string{"project": cfg.Server.Project}, text(false, "stopped\n"))
		},
	}
	cmd.Flags().BoolVar(&plan, "plan", false, "show what would be stopped without doing it")
	return cmd
}

type statusResult struct {
	Containers []server.Container `json:"containers"`
	API        struct {
		URL     string `json:"url"`
		Healthy bool   `json:"healthy"`
		Version string `json:"version,omitempty"`
		Error   string `json:"error,omitempty"`
	} `json:"api"`
	// Refusal: why the native server on Windows refuses to run (the
	// supervisor's refusal, the identity check's), shown when the API is
	// not healthy.
	Refusal string `json:"refusal,omitempty"`
}

func newServerStatusCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the local server's containers and API health",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server status"); err != nil {
				return err
			}
			var res statusResult
			res.Containers, err = runtimeFor(cfg).Status(cmd.Context())
			if err != nil {
				return redacted(err, sec)
			}
			res.API.URL = cfg.Server.URL
			if cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 5*time.Second); err == nil {
				if _, err := cl.Health(cmd.Context()); err != nil {
					res.API.Error = err.Error()
				} else if v, err := cl.Version(cmd.Context()); err == nil {
					res.API.Healthy, res.API.Version = true, v.APIVersion
				}
			}
			var failed error
			if !res.API.Healthy {
				msg := "the server is not running or not healthy"
				if n, ok := runtimeFor(cfg).(server.Native); ok {
					res.Refusal = server.Redact(n.Refusal(cmd.Context()), sec)
				}
				if res.Refusal != "" {
					msg += ": " + res.Refusal
				}
				failed = &output.Error{Code: output.Blocked, Message: msg}
			}
			return e.report("server status", res, func() string { return statusText(res) }, failed)
		},
	}
}

func statusText(r statusResult) string {
	var b strings.Builder
	if len(r.Containers) == 0 {
		b.WriteString("no container: the server is not running (backsight server start)\n")
	}
	for _, c := range r.Containers {
		fmt.Fprintf(&b, "%-10s %s %s\n", c.Service, c.State, c.Health)
	}
	if r.API.Healthy {
		fmt.Fprintf(&b, "API %s healthy, Hindsight %s\n", r.API.URL, r.API.Version)
	} else {
		fmt.Fprintf(&b, "API %s not running or not healthy\n", r.API.URL)
	}
	if r.Refusal != "" {
		fmt.Fprintf(&b, "refused: %s\n", r.Refusal)
	}
	return b.String()
}

func newServerCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "server", Short: "Manage the local Hindsight server", Args: cobra.NoArgs}
	cmd.AddCommand(newServerRenderCmd(e), newServerInstallCmd(e), newServerStartCmd(e), newServerStopCmd(e), newServerStatusCmd(e), newServerLLMCmd(e), newServerUpgradeCmd(e), newServerTokenCmd(e), newServerExposeCmd(e), newServerNativeCheckCmd(e), newServerSuperviseCmd(e), newServerRuntimeCmd(e))
	return cmd
}

// loadServerConfig reads config and secrets for server commands.
func loadServerConfig() (config.Config, config.Secrets, error) {
	d, home, err := machine()
	if err != nil {
		return config.Config{}, config.Secrets{}, err
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, config.Secrets{}, &output.Error{Code: output.NeedsUser, Message: "no config at " + d.ConfigFile() + ": run backsight setup"}
	}
	if err != nil {
		return cfg, config.Secrets{}, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return cfg, sec, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	return cfg, sec, nil
}

// pinGuard refuses to deploy this binary's pin over another deployed
// version (decision 0067 block review): server start, install and render
// would move the server without a safety backup or a rollback. server
// upgrade moves it to a newer pin, update apply brings a binary pinning a
// newer deployed version. A digest set in config.toml is the user's own
// choice (restore names it for an archive of another version), and a
// project not deployed yet has nothing to protect.
func pinGuard(cfg config.Config, rt server.Runtime) error {
	if cfg.Server.Digest != "" {
		return nil
	}
	deployed, err := rt.Deployed()
	if err != nil {
		return blocked(err)
	}
	pin := rt.Version()
	if deployed == "" {
		return nil
	}
	cmp, ok := rt.ComparePins(deployed, pin)
	var msg string
	switch {
	case ok && cmp == 0:
		return nil
	case ok && cmp < 0:
		msg = fmt.Sprintf("the server runs %s, older than this binary's %s: run backsight server upgrade (a verified backup first, rolled back on any failure)", deployed, pin)
	case ok:
		msg = fmt.Sprintf("the server runs %s, newer than this binary's %s: run backsight update apply", deployed, pin)
	default:
		msg = fmt.Sprintf("the server runs %s and this binary pins %s, which cannot be ordered: run backsight server upgrade --allow-unordered to deploy this binary's pin, or backsight update apply if the server's is the newer", deployed, pin)
	}
	return &output.Error{Code: output.Blocked, Message: msg + ": nothing was changed"}
}

// renderOn refuses every render while a consent rotation journal exists.
// Only the rotation transaction itself uses renderOnRotation below.
func renderOn(rt server.Runtime, sec config.Secrets, resume string) (server.Files, error) {
	if sec.PendingConsentRotation != nil {
		return server.Files{}, pendingConsentError(sec.PendingConsentRotation)
	}
	return renderOnRotation(rt, sec, resume)
}

// renderOnRotation renders for the journaled rotation or its recovery. Missing
// secrets become a needs_user error telling the user what to run and resume.
func renderOnRotation(rt server.Runtime, sec config.Secrets, resume string) (server.Files, error) {
	host, _ := os.Hostname()
	f, err := rt.Render(sec, host)
	var missing *server.MissingSecretsError
	switch {
	case errors.As(err, &missing):
		return f, needSecrets(missing.Names, resume)
	case err != nil:
		return f, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	return f, nil
}

var secretWhy = map[string]string{
	"llm_api_key": "the server's extraction LLM needs its key",
	"api_key":     "clients authenticate to the server with it",
	"ui_key":      "the control plane UI login",
	"db_password": "the database password",
}

func needSecrets(names []string, resume string) error {
	e := &output.Error{Code: output.NeedsUser, Secrets: names, Resume: resume}
	for _, n := range names {
		e.Actions = append(e.Actions, output.Action{Kind: "run_as_user", Cmd: "backsight secret set " + n, Why: secretWhy[n]})
	}
	e.Message = (&server.MissingSecretsError{Names: names}).Error() + "; then rerun " + resume
	return e
}

// requireLocal refuses a server command on a client of a remote server,
// naming the server and the command to run on its host.
func requireLocal(cfg config.Config, command string) error {
	if cfg.Server.Mode != "local" {
		return &output.Error{Code: output.Usage, Message: "this PC is a client of the server at " + cfg.Server.URL + ": run backsight " + command + " on that server's host"}
	}
	return nil
}

type renderResult struct {
	Dir string `json:"dir"`
	server.Changes
	Plan bool `json:"plan"`
	// the native runtime's files, for the text: server.env and the units
	envFile string
	units   []string
}

// nativeRender is r naming the native runtime's files.
func nativeRender(r renderResult, n server.Native) renderResult {
	r.envFile = n.EnvFile()
	r.units = n.ServiceFiles()
	return r
}

func newServerRenderCmd(e *env) *cobra.Command {
	var plan bool
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Write compose.yaml and .env for the local server from config and secrets",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server render"); err != nil {
				return err
			}
			d, _, err := machine()
			if err != nil {
				return err
			}
			if err := requireConsentState(d, cfg, sec); err != nil {
				return err
			}
			rt := runtimeFor(cfg)
			if err := pinGuard(cfg, rt); err != nil {
				return err
			}
			f, err := renderOn(rt, sec, "backsight server render")
			if err != nil {
				return err
			}
			res := renderResult{Dir: cfg.Server.ComposeDir, Plan: plan}
			if n, ok := rt.(server.Native); ok {
				res = nativeRender(res, n)
			}
			if plan {
				res.Changes, err = rt.Diff(f)
			} else {
				unlock, lerr := serverLock(d, "server render")
				if lerr != nil {
					return lerr
				}
				defer unlock()
				if cfg, sec, err = loadServerConfig(); err != nil {
					return err
				}
				if err := requireConsentState(d, cfg, sec); err != nil {
					return err
				}
				rt = runtimeFor(cfg)
				if err := pinGuard(cfg, rt); err != nil {
					return err
				}
				if f, err = renderOn(rt, sec, "backsight server render"); err != nil {
					return err
				}
				res.Changes, err = rt.Write(f)
			}
			if err != nil {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			return e.emit("server render", res, func() string { return renderText(res) })
		},
	}
	cmd.Flags().BoolVar(&plan, "plan", false, "show what would change without writing")
	return cmd
}

func renderText(r renderResult) string {
	verb := map[bool]string{true: "written", false: "unchanged"}
	if r.Plan {
		verb = map[bool]string{true: "would be written", false: "unchanged"}
	}
	if r.envFile != "" {
		// Changes says whether any unit changed, not which.
		return fmt.Sprintf("%s: %s\n%s: %s\n", r.envFile, verb[r.Env], strings.Join(r.units, " and "), verb[r.Units])
	}
	return fmt.Sprintf("%s: %s\n%s: %s\n",
		filepath.Join(r.Dir, "compose.yaml"), verb[r.Compose], filepath.Join(r.Dir, ".env"), verb[r.Env])
}

func checkProvider(ctx context.Context, cfg config.Config, sec config.Secrets) (server.ProviderResult, error) {
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 3*time.Minute) // a slow model still answers
	if err != nil {
		return server.ProviderResult{}, blocked(err)
	}
	res, err := server.CheckProvider(ctx, cl, cfg.Server.Bank, cfg.LLM.DisplayProvider())
	var pe *server.ProviderError
	if errors.As(err, &pe) && pe.KeyRejected {
		// The user's to fix: the key, then the same command again.
		return res, &output.Error{Code: output.NeedsUser, Secrets: []string{"llm_api_key"},
			Message: pe.Error() + ": set the right key with backsight secret set llm_api_key",
			Actions: []output.Action{{Kind: "run_as_user", Cmd: "backsight secret set llm_api_key", Why: "the provider refused the key the server was given"}}}
	}
	if err != nil {
		return res, redacted(err, sec) // provider errors may echo a key
	}
	return res, nil
}

func newServerLLMCmd(e *env) *cobra.Command {
	llm := &cobra.Command{Use: "llm", Short: "Check the server's extraction LLM", Args: cobra.NoArgs}
	llm.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "Extract facts from a fixed sample without storing them (auth, model, output, language)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server llm check"); err != nil {
				return err
			}
			res, err := checkProvider(cmd.Context(), cfg, sec)
			if err != nil {
				return err
			}
			return e.emit("server llm check", res, func() string {
				var b strings.Builder
				fmt.Fprintf(&b, "%s/%s: %d fact(s) in English, %d input and %d output tokens\n", cfg.LLM.DisplayProvider(), cfg.LLM.Model, res.Facts, res.InputTokens, res.OutputTokens)
				for _, f := range res.Sample {
					fmt.Fprintf(&b, "  - %s\n", f)
				}
				return b.String()
			})
		},
	})
	return llm
}

// serverLock serialises commands that rewrite the compose project; none
// runs while maintenance or a restore is in progress (restore takes the
// lock itself).
func serverLock(d paths.Dirs, command string) (func(), error) {
	return serverLockFor(d, command, false)
}

// serverLockFor is serverLock; keyStep lets a restore's marker at its key
// step through (server start finishes that restore).
func serverLockFor(d paths.Dirs, command string, keyStep bool) (func(), error) {
	if held := state.Inspect(d.MaintenanceLock()); held != nil && !held.Stale {
		return nil, &output.Error{Code: output.Blocked, Message: "maintenance in progress: " + held.Error()}
	}
	if err := refuseWhileBusy(d); err != nil && !keyStep {
		return nil, err
	}
	l, _, err := state.Acquire(filepath.Join(d.LocksDir(), "server.lock"), command)
	if err != nil {
		return nil, &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	return func() { _ = l.Release() }, nil
}

// serverMaintenanceLock takes the maintenance lock and server.lock, as
// server upgrade does, for a command that restarts the server on another
// key or address: hooks queue and jobs skip until it is done or rolled
// back. note names a stale maintenance lock it broke.
func serverMaintenanceLock(d paths.Dirs, command string) (unlock func(), note string, err error) {
	if restoreIncomplete(d) {
		return nil, "", restoreIncompleteError(d)
	}
	ml, note, err := acquireMaintenance(d, command)
	if err != nil {
		return nil, "", err
	}
	sl, _, err := state.Acquire(filepath.Join(d.LocksDir(), "server.lock"), command)
	if err != nil {
		_ = ml.Release()
		return nil, "", &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	return func() { _ = sl.Release(); _ = ml.Release() }, note, nil
}

// redacted is blocked() with every known secret value masked: Docker and
// provider output can quote configuration, and another backsight's error
// (over ssh) its actions and questions too.
func redacted(err error, sec config.Secrets) error {
	var oe *output.Error
	if errors.As(err, &oe) {
		out := *oe
		out.Message = server.Redact(oe.Message, sec)
		if oe.Actions != nil {
			out.Actions = make([]output.Action, len(oe.Actions))
			for i, a := range oe.Actions {
				a.Cmd, a.Why = server.Redact(a.Cmd, sec), server.Redact(a.Why, sec)
				out.Actions[i] = a
			}
		}
		out.Questions = redactedTree(oe.Questions, sec)
		return &out
	}
	return &output.Error{Code: output.Blocked, Message: server.Redact(err.Error(), sec)}
}

// redactedTree is v with sec's values masked in every string it holds, as
// its JSON form; v itself when it holds none.
func redactedTree(v any, sec config.Secrets) any {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil // never shown unmasked
	}
	if s := string(raw); server.Redact(server.Redact(s, sec), jsonEscaped(sec)) == s {
		return v
	}
	var tree any
	if json.Unmarshal(raw, &tree) != nil {
		return nil
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			return server.Redact(t, sec)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return x
	}
	return walk(tree)
}

// jsonEscaped is sec with each value as JSON writes it inside a string:
// a value holding " \ < > & or a control character is escaped there, and
// masking its raw form would miss it.
func jsonEscaped(sec config.Secrets) config.Secrets {
	esc := func(v string) string {
		b, _ := json.Marshal(v)
		return strings.TrimSuffix(strings.TrimPrefix(string(b), `"`), `"`)
	}
	out := config.Secrets{APIKey: esc(sec.APIKey), UIKey: esc(sec.UIKey), DBPassword: esc(sec.DBPassword), LLMAPIKey: esc(sec.LLMAPIKey), BackupIdentity: esc(sec.BackupIdentity)}
	if sec.PendingConsentRotation != nil {
		pending := *sec.PendingConsentRotation
		if pending.PreviousConsent != nil {
			record := *pending.PreviousConsent
			pending.PreviousConsent = &record
		}
		if pending.NextConsent != nil {
			record := *pending.NextConsent
			pending.NextConsent = &record
		}
		pending.PreviousAPIKey = esc(pending.PreviousAPIKey)
		out.PendingConsentRotation = &pending
	}
	return out
}

func installWarnings(cfg config.Config) []string {
	var w []string
	if h := os.Getenv("DOCKER_HOST"); h != "" && !strings.HasPrefix(h, "unix://") && !strings.HasPrefix(h, "npipe://") {
		w = append(w, "DOCKER_HOST="+h+": the containers and their .env secrets go to that engine, while health checks use "+cfg.Server.URL)
	}
	if (target.Target{URL: cfg.Server.URL}).Cleartext() {
		w = append(w, "the API key travels unencrypted to "+cfg.Server.URL)
	}
	return w
}
