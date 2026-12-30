package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/claudecfg"
	"github.com/Barben360/backsight/internal/claudecode"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/doctor"
	"github.com/Barben360/backsight/internal/feedback/ledgerdb"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/index"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/selfcheck"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/termstyle"
)

// probes sets the machine probes; tests replace it.
var probes = realProbes

func realProbes(e *doctor.Env) {
	e.ManagedDir = claudecode.ManagedDir(runtime.GOOS)
	e.Docker = func(ctx context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		// The runtime's engine needs no config.
		eng, err := runtimeFor(config.Config{}).Engine(ctx)
		return eng.Version, err
	}
	e.ComposeOwner = func(ctx context.Context) error {
		cfg, err := config.Load(e.Dirs.ConfigFile(), e.Dirs, e.Home)
		if err != nil {
			return err
		}
		d, ok := runtimeFor(cfg).(server.Docker)
		if !ok {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return d.CheckOwner(ctx)
	}
	e.GPUs = doctor.LocalGPUs
	e.FreeBytes = doctor.FreeBytes
	if runtime.GOOS == "linux" {
		e.Linger = func() (bool, error) {
			out, err := exec.Command("loginctl", "show-user", strconv.Itoa(os.Getuid()), "-p", "Linger", "--value").Output()
			return strings.TrimSpace(string(out)) == "yes", err
		}
	}
	e.ClaudePlugins = func(profile string) ([]byte, error) {
		var env []string
		if profile != "" {
			env = []string{"CLAUDE_CONFIG_DIR=" + profile}
		}
		return claudeRunner.Run(context.Background(), env, "plugin", "list", "--json")
	}
	e.SelfCheck = func() state.SelfCheck {
		exe, err := selfExe()
		if err != nil {
			return state.SelfCheck{Status: selfcheck.Failed, Detail: "cannot locate the running binary: " + err.Error()}
		}
		return selfcheck.Current(e.Dirs, exe)
	}
	e.ReferenceServer = referenceServer
	e.ExposureDetail = func() (string, string) { return exposureDetail(e.Dirs, e.Home) }
	e.ConfigEdits = func(profile string) ([]claudecfg.FileResult, error) {
		c, err := newClientEnv(e.Dirs, e.Home, profile, e.ManagedDir)
		if err != nil {
			return nil, err
		}
		edits, _, err := c.ownedEdits()
		if err != nil {
			return nil, err
		}
		return claudecfg.Plan(edits)
	}
	e.Scheduler = func() (doctor.SchedulerEntries, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return schedulerEntries(ctx, e.Dirs)
	}
	e.CodexRun = toolRunner(harnessid.Codex)
	e.CodexTools = func(ctx context.Context) (map[string]map[string]any, error) {
		return servedAnnotations(ctx, e.Dirs, e.Home)
	}
	e.VibeRun = toolRunner(harnessid.Vibe)
	e.VibeTools = func(ctx context.Context) (map[string]map[string]any, error) {
		return servedInputSchemas(ctx, e.Dirs, e.Home, vibe)
	}
}

// servedTools lists the tools the memory server serves one adapter, from
// this binary's server built with this machine's config (the tools it
// serves depend on it), over an in-memory connection: nothing is started,
// nothing is called.
func servedTools(ctx context.Context, d paths.Dirs, home string, adapter harness.Adapter) ([]*mcp.Tool, error) {
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	srv := newMCPServer(mcpDeps{dirs: d, home: home, cfg: cfg, adapter: adapter})
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "backsight-doctor"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cs.Close() }()
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		return nil, err
	}
	return list.Tools, nil
}

// servedAnnotations are the annotations of the tools the memory server
// serves Codex, by tool (the codex-tools check reads them).
func servedAnnotations(ctx context.Context, d paths.Dirs, home string) (map[string]map[string]any, error) {
	tools, err := servedTools(ctx, d, home, codex)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for _, t := range tools {
		m := map[string]any{}
		if t.Annotations != nil {
			raw, err := json.Marshal(t.Annotations)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
		}
		out[t.Name] = m
	}
	return out, nil
}

// servedInputSchemas are the input-schema properties of the tools the
// memory server serves adapter, by tool: what a client's strict
// re-validation of a hook rewrite checks against (Mistral Vibe's, 0104 D4;
// the vibe-tools check reads them).
func servedInputSchemas(ctx context.Context, d paths.Dirs, home string, adapter harness.Adapter) (map[string]map[string]any, error) {
	tools, err := servedTools(ctx, d, home, adapter)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for _, t := range tools {
		props := map[string]any{}
		if schema, ok := t.InputSchema.(map[string]any); ok {
			if p, ok := schema["properties"].(map[string]any); ok {
				props = p
			}
		}
		out[t.Name] = props
	}
	return out, nil
}

// hindsightTimeout bounds each Hindsight call of doctor and report.
const hindsightTimeout = 10 * time.Second

// doctorEnv is doctor's view of this machine. The runtime probes go
// through the server runtime's own runners (tests fake those), the machine
// probes after them (tests replace those whole).
func doctorEnv(d paths.Dirs, home string) doctor.Env {
	denv := doctor.Env{Dirs: d, Home: home, Getenv: os.Getenv, Profile: wiredProfile(claudeCode), Timeout: hindsightTimeout}
	denv.Cwd, _ = os.Getwd()
	runtimeProbes(&denv)
	denv.MetricsIndex = func() (doctor.IndexFacts, error) { return indexFacts(context.Background(), d, home) }
	denv.LedgerFacts = func() (ledgerdb.LedgerFacts, error) { return ledgerdb.Facts(ledgerOptions(d, home)) }
	denv.KeptOut = func(cfg config.Config) func(string) (string, bool) { return keptOutWhy(d, home, cfg) }
	if doctorGOOS == "windows" {
		denv.ShimCopies = func() []string { return shimCopies(filepath.Join(d.Data, "bin", plugin.ShimName("windows"))) }
		denv.GitBash = &doctor.GitBashProbe{Getenv: os.Getenv, LookPath: exec.LookPath, Exists: func(p string) bool {
			fi, err := os.Stat(p)
			return err == nil && fi.Mode().IsRegular()
		}}
	}
	probes(&denv)
	return denv
}

// indexFactsTimeout bounds doctor's read of the metrics index (a lock or
// a disk that hangs reports the class timeout); inspectIndex is
// index.Inspect (tests slow it down).
var (
	indexFactsTimeout = 5 * time.Second
	inspectIndex      = index.Inspect
)

// indexFacts reads the metrics index for doctor, read-only (Inspect creates
// and migrates nothing). A failure comes back as its class alone: doctor
// output goes into report bundles, which must not carry paths. An index
// that exists but cannot be read is "corrupt", unless a stopped rebuild
// already says so.
func indexFacts(ctx context.Context, d paths.Dirs, home string) (doctor.IndexFacts, error) {
	ctx, cancel := context.WithTimeout(ctx, indexFactsTimeout)
	defer cancel()
	st, err := inspectIndex(ctx, indexOptions(d, home, nil))
	// The deadline only counts when it cost the read: Inspect returns a nil
	// error with Readable=false when the context ends inside its row reads.
	if ctx.Err() != nil && (err != nil || st.Exists && !st.Readable) {
		return doctor.IndexFacts{}, errors.New("timeout")
	}
	if err != nil {
		return doctor.IndexFacts{}, errors.New(index.Class(err))
	}
	f := doctor.IndexFacts{
		Built: st.Exists, Newer: st.Newer, File: st.File, Size: st.Size, Schema: st.Schema, Head: st.Head,
		StoppedAt: st.StoppedAt, MigrateFailedAt: st.MigrateFailedAt,
		Errors24h: st.Errors24h, ErrorsByReason: st.Errors24hByReason, LagSeconds: st.LagSeconds,
	}
	if st.Filesystem.Kind != index.FSLocal {
		f.Folder = st.Filesystem.Name
		if f.Folder == "" {
			f.Folder = string(st.Filesystem.Kind)
		}
	}
	if st.Exists && !st.Readable && st.StoppedAt.IsZero() {
		return f, errors.New(index.Class(index.ErrUnreadable))
	}
	return f, nil
}

// nativeProbeWait bounds the native runtime's probes (systemctl, psql,
// pg_controldata, loginctl); switchProbeWait the other runtime's size.
var (
	nativeProbeWait = 20 * time.Second
	switchProbeWait = 15 * time.Second
)

// runtimeProbes read the server runtime's side of doctor (decision 0078):
// the native runtime's guards and the last runtime switch. Read-only:
// systemctl show, loginctl show-user, psql's SHOW fsync, pg_controldata,
// /proc, and the other runtime's files and sizes.
func runtimeProbes(e *doctor.Env) {
	e.Native = func(ctx context.Context) (doctor.NativeFacts, error) { return nativeFacts(ctx, e.Dirs, e.Home) }
	e.Switch = func() (*state.RuntimeSwitch, string) { return lastSwitch(e.Dirs, e.Home, false) }
}

// nativeFacts reads the native install's guards; a fact it cannot read is
// in Unread under its check's id.
func nativeFacts(ctx context.Context, d paths.Dirs, home string) (doctor.NativeFacts, error) {
	var f doctor.NativeFacts
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil {
		return f, err
	}
	n, ok := runtimeFor(cfg).(server.Native)
	if !ok {
		return f, errors.New("config.toml does not name the native runtime")
	}
	if n.Err != nil {
		return f, n.Err
	}
	ctx, cancel := context.WithTimeout(ctx, nativeProbeWait)
	defer cancel()
	f.Unread = map[string]error{}
	unread := func(id string, err error) {
		if err != nil {
			f.Unread[id] = err
		}
	}
	if nativeGOOS == "windows" {
		windowsFacts(ctx, &f, n, d, unread)
	} else {
		f.Units, err = n.UnitStates(ctx)
		unread("native-unit", err)
	}
	f.Fsync, err = n.Fsync(ctx)
	unread("native-fsync", err)
	f.Identity = n.CheckInstance(ctx)
	f.Owner = n.CheckOwner(ctx)
	strays, err := n.Strays()
	unread("native-stray", err)
	for _, s := range strays {
		f.Strays = append(f.Strays, s.PID)
	}
	if !f.Windows {
		f.Linger, err = linger()
		unread("native-linger", err)
	}
	unread("native-home", f.ReadHome(n.Home()))
	v, err := n.Deployed()
	if fe := (*server.ForeignNativeError)(nil); errors.As(err, &fe) {
		err = nil // another install's unit: native-owner says so; this install's venv is the pin's
	}
	if v == "" {
		v = n.Version()
	}
	f.Venv, f.Pin = n.VenvDir(v), n.VenvDir(n.Version())
	if err == nil {
		f.VenvDiff, err = doctor.NativeVenvDiff(f.Venv)
	}
	unread("native-venv", err)
	if f.Windows {
		f.DLLManifest = n.DLLManifest()
		f.DLLProblems, f.DLLCopies, err = n.DLLProblems(v)
		unread("native-dlls", err)
	}
	refused, _ := filepath.Glob(n.InstanceDir() + ".refused-*")
	for _, p := range refused {
		if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
			f.Refused = append(f.Refused, p)
		}
	}
	return f, nil
}

// doctorGOOS is the OS doctor checks this machine as; tests replace it.
var doctorGOOS = runtime.GOOS

// shimCopies are the shim's current.exe.old-<n> copies a swap left
// (pointShimWindows), sorted.
func shimCopies(shim string) []string {
	ents, _ := os.ReadDir(filepath.Dir(shim))
	var out []string
	for _, e := range ents {
		n, ok := strings.CutPrefix(e.Name(), filepath.Base(shim)+".old-")
		if ok && n != "" && strings.Trim(n, "0123456789") == "" {
			out = append(out, filepath.Join(filepath.Dir(shim), e.Name()))
		}
	}
	return out
}

// nativeGOOS is the OS the native runtime runs on, for doctor and the
// SessionStart hook; tests replace it.
var nativeGOOS = runtime.GOOS

// windowsFacts reads what replaces the units and linger on Windows
// (decision 0080): the scheduled task, the supervisor's answer, and the
// DACLs of the data root, the config directory and both secret files.
func windowsFacts(ctx context.Context, f *doctor.NativeFacts, n server.Native, d paths.Dirs, unread func(string, error)) {
	f.Windows, f.Project, f.TaskName, f.LogDir, f.StartOnSession = true, n.Cfg.Server.Project, n.TaskName(), n.LogDir(), n.Cfg.Server.StartOnSession
	f.Stopped, f.LastRefusal = n.Stopped(), n.LastRefusal()
	var err error
	f.Task, err = n.TaskState(ctx)
	unread("native-task", err)
	f.Supervisor, err = n.SupervisorStatus(ctx)
	unread("supervisor", err)
	for _, p := range []string{d.Data, d.Config, d.SecretsFile(), n.EnvFile()} {
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue // nothing there to read
		}
		pp := doctor.PrivatePath{Path: p, Dir: err == nil && fi.IsDir()}
		pp.Readers, pp.Err = otherReaders(p)
		f.Private = append(f.Private, pp)
	}
}

// otherReaders lists who but the user, SYSTEM and Administrators can read
// p (fsutil.OtherReaders); tests replace it.
var otherReaders = fsutil.OtherReaders

// keptSizeFresh is how long the size a switch measured of what it kept
// stands for it in doctor.
const keptSizeFresh = 24 * time.Hour

// lastSwitch is state.json's last runtime switch and, once it ended, the
// other runtime's data kept since: what server runtime clean deletes
// (ruling R43), "" when nothing of it is here or it cannot be told. Its
// size is the one the switch measured, for a day; after that, only when
// live (doctor --json): docker system df or a du of the native directory
// can take seconds, too long for every doctor, report and maintain run.
func lastSwitch(d paths.Dirs, home string, live bool) (*state.RuntimeSwitch, string) {
	st, err := state.Load(d.StateFile())
	if err != nil || st.RuntimeSwitch == nil {
		return nil, ""
	}
	rs := st.RuntimeSwitch
	if rs.Step == "running" {
		return rs, ""
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil || cfg.Server.Mode != "local" {
		return rs, ""
	}
	c, ok := runtimeFor(configOfKind(cfg, otherRuntime(cfg.RuntimeKind()))).(server.Cleaner)
	if !ok {
		return rs, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), switchProbeWait)
	defer cancel()
	if left, err := c.Leftover(ctx); err != nil || !left {
		return rs, ""
	}
	switch {
	case !rs.KeptAt.IsZero() && time.Since(rs.KeptAt) < keptSizeFresh:
		return rs, c.CleanWhat() + " (" + sizeText(rs.KeptBytes) + ")"
	case live:
		size := "size unknown"
		if n, err := c.CleanSize(ctx); err == nil {
			size = sizeText(n)
		}
		return rs, c.CleanWhat() + " (" + size + ")"
	}
	return rs, c.CleanWhat()
}

func newDoctorCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check the memory stack and Claude Code wiring (read-only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			// At a terminal each check prints as soon as it is done (issue
			// 270), so the splash and the first lines come at once rather
			// than after the slowest probe; elsewhere the report is written
			// whole at the end. The bytes are the same either way.
			streamed := 0
			var onCheck func(doctor.Check)
			if !e.json && isTerminal(termstyle.Raw(e.stdout)) {
				st := termstyle.StyleOf(e.stdout)
				onCheck = func(c doctor.Check) {
					_, _ = io.WriteString(e.stdout, maskTokenText(checkText(st, c)))
					streamed++
				}
			}
			rep := runDoctorSized(cmd, d, home, e.json, onCheck)
			var failed error
			if rep.Errors > 0 {
				failed = shownError{&output.Error{Code: output.Blocked, Message: fmt.Sprintf("%d check(s) failed", rep.Errors)}}
			}
			return e.report("doctor", rep, func() string {
				st := termstyle.StyleOf(e.stdout)
				var b strings.Builder
				// The checks not streamed yet: none when every one was.
				for _, c := range rep.Checks[min(streamed, len(rep.Checks)):] {
					b.WriteString(checkText(st, c))
				}
				b.WriteString(countsText(st, rep))
				return b.String()
			}, failed)
		},
	}
}

var statusLabel = map[doctor.Status]string{doctor.OK: "ok", doctor.Info: "info", doctor.Warn: "WARN", doctor.Error: "ERROR"}

// doctorText is doctor's report; st colors the status words, the fixes
// and the counts that are not zero.
func doctorText(st termstyle.Style, r doctor.Report) string {
	var b strings.Builder
	for _, c := range r.Checks {
		b.WriteString(checkText(st, c))
	}
	b.WriteString(countsText(st, r))
	return b.String()
}

// checkText is one check's lines of the report.
func checkText(st termstyle.Style, c doctor.Check) string {
	var b strings.Builder
	pad := strings.Repeat(" ", 19)
	fmt.Fprintf(&b, "%s %-11s %s\n", statusCell(st, statusLabel[c.Status], 6), c.ID, c.Summary)
	if c.Detail != "" {
		fmt.Fprintf(&b, "%s%s\n", pad, c.Detail)
	}
	if c.Fix != "" {
		fmt.Fprintf(&b, "%sfix: %s\n", pad, st.Paint(termstyle.Command, c.Fix))
	}
	return b.String()
}

// countsText is the report's last line, after a blank one.
func countsText(st termstyle.Style, r doctor.Report) string {
	errs, warns := fmt.Sprintf("%d error(s)", r.Errors), fmt.Sprintf("%d warning(s)", r.Warnings)
	if r.Errors > 0 {
		errs = st.Paint(termstyle.Fail, errs)
	}
	if r.Warnings > 0 {
		warns = st.Paint(termstyle.Warn, warns)
	}
	return fmt.Sprintf("\n%s, %s\n", errs, warns)
}

// runDoctor runs every check (doctor and the jobs maintain snapshot).
func runDoctor(cmd *cobra.Command, d paths.Dirs, home string) doctor.Report {
	return runDoctorSized(cmd, d, home, false, nil)
}

// runDoctorSized is runDoctor; sized also measures what a runtime switch
// kept when the switch's own measure is older than a day (doctor --json);
// onCheck, when set, is told each check as soon as it is done.
func runDoctorSized(cmd *cobra.Command, d paths.Dirs, home string, sized bool, onCheck func(doctor.Check)) doctor.Report {
	denv := doctorEnv(d, home)
	denv.OnCheck = onCheck
	if sized {
		denv.Switch = func() (*state.RuntimeSwitch, string) { return lastSwitch(d, home, true) }
	}
	return doctorRun(cmd.Context(), denv)
}

// referenceServer asks the reference server's /health, then, for a
// loopback server, which Docker container publishes its port: its compose
// project gives the stop command (0067 block 4). Read-only.
func referenceServer(ctx context.Context, rawURL string) (doctor.RefServer, error) {
	cl, err := hindsight.New(rawURL, "", 5*time.Second)
	if err != nil {
		return doctor.RefServer{}, err
	}
	if _, err := cl.Health(ctx); errors.Is(err, hindsight.ErrUnreachable) || errors.Is(err, hindsight.ErrTimeout) {
		return doctor.RefServer{}, nil
	}
	srv := doctor.RefServer{Running: true} // it answered, healthy or not
	port := localPort(rawURL)
	if port == "" {
		return srv, nil // another machine: its Docker is not this one's
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := composeRunner.Run(ctx, "ps", "--filter", "publish="+port, "--format", `{{.Label "com.docker.compose.project"}}`+"\t"+`{{.Names}}`)
	if err == nil {
		srv.Stop, srv.Start = stopCommands(string(out))
	}
	return srv, nil
}

// localPort is the port of a server URL on this machine (localhost or a
// loopback address), "" for another machine or a URL without a port.
func localPort(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Port() == "" {
		return ""
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return ""
	}
	return u.Port()
}

// stopCommands turns `docker ps` lines (compose project, tab, container
// name) into the commands that stop and start that server: the whole
// compose project when there is one, else the container. A project or a
// name that is not a plain one is never put in a command the user would
// paste (0067 block 4 review rules).
func stopCommands(ps string) (stop, start string) {
	for _, line := range strings.Split(ps, "\n") {
		project, name, _ := strings.Cut(strings.TrimRight(line, " \r"), "\t")
		switch {
		case project != "":
			if composeProject.MatchString(project) {
				return "docker compose -p " + project + " stop", "docker compose -p " + project + " start"
			}
		case name != "":
			if containerName.MatchString(name) {
				return "docker stop " + name, "docker start " + name
			}
		}
	}
	return "", ""
}

var (
	// composeProject is a name Compose accepts for a project.
	composeProject = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	// containerName is a name Docker accepts for a container.
	containerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)
