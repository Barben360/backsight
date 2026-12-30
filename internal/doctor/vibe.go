package doctor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/plugin"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/stats"
	"github.com/Barben360/backsight/internal/vibecfg"
)

// Mistral Vibe's checks (block 8, https://github.com/Barben360/backsight/issues/510;
// 0104 D2, D3's doctor-observable rows, D4, D5, D8). They run only once
// client install wired Vibe (its state entry): a machine without Vibe
// reads no line of them. Codex's are codex.go's; what differs is named in
// each check.

// VibeProbes are what the Vibe checks ask outside backsight's files.
type VibeProbes struct {
	// VibeRun runs the vibe command (nil: the version check is not asked).
	VibeRun harness.Runner
	// VibeTools are the input-schema properties of the memory tools the
	// server serves Mistral Vibe, by tool (nil: not checked).
	VibeTools func(ctx context.Context) (map[string]map[string]any, error)
}

// vibeHeartbeatSlack bounds the sessions the heartbeat judges and the hook
// run that counts as a session's own: Mistral Vibe fires session_start
// when the session starts (unlike Codex, at the first prompt), so no grace
// period is needed; the minute covers the store write and the clock jitter
// between Vibe's clock and backsight's.
const vibeHeartbeatSlack = time.Minute

// vibeChecks are Mistral Vibe's checks, nil when Vibe is not wired here.
func vibeChecks(ctx context.Context, env Env, now time.Time) []Check {
	st, err := state.Load(env.Dirs.StateFile())
	if err != nil {
		return nil
	}
	entry := st.ClientOf(harnessid.Vibe)
	if entry == nil || entry.PluginVersion == "" {
		return nil
	}
	vibe := harness.Vibe{}
	henv := harness.Env{Home: env.Home, Profile: entry.Profile, Run: env.VibeRun}
	dir := vibe.Locate(henv).Dir
	shim := filepath.Join(env.Dirs.Data, "bin", plugin.ShimName(runtime.GOOS))

	out := []Check{checkVibeVersion(ctx, vibe, henv, dir, env.VibeRun != nil)}
	// Everything else reads files, not the vibe command: a missing command
	// does not hide them (unlike Codex's, which ask the command).
	out = append(out, checkVibePlugin(ctx, vibe, henv))
	out = append(out, checkVibeDrift(vibe, henv, entry, st.ShimTarget, env.Dirs.Data, env.Getenv("BACKSIGHT_HOME"), shim))
	run, ran := state.LastHookRun(env.Dirs, harnessid.Vibe)
	out = append(out, checkVibeHooks(vibe, henv, entry.WiredAt, run, ran, now))
	if env.VibeTools != nil {
		out = append(out, checkVibeTools(ctx, env.VibeTools))
	}
	out = append(out, checkVibeRecords(env.Dirs.TelemetryDir(), now))
	out = append(out, checkVibeName(vibe, henv))
	out = append(out, checkVibeShim(shim, entry.ShimSHA256))
	return out
}

// checkVibeVersion: the vibe command answers with a version at least the
// oldest one backsight was verified on (0104 D8).
func checkVibeVersion(ctx context.Context, vibe harness.Vibe, env harness.Env, dir string, asked bool) Check {
	c := Check{ID: "vibe"}
	if !asked {
		c.Status, c.Summary = Info, "Mistral Vibe wired in "+dir+"; the vibe command is not asked here"
		return c
	}
	v, err := vibe.Detect(ctx, env)
	switch {
	case errors.Is(err, harness.ErrMissing):
		c.Status, c.Summary = Warn, "backsight is wired into Mistral Vibe ("+dir+") but the vibe command is not found"
		c.Fix = "install Mistral Vibe (pip install mistral-vibe) or put vibe on the PATH"
	case err != nil:
		c.Status, c.Summary, c.Detail = Warn, "cannot run vibe --version", err.Error()
	case !versionAtLeast(v, vibe.MinVersion()):
		c.Status, c.Summary = Error, fmt.Sprintf("Mistral Vibe %s is older than %s, the oldest version backsight was verified on", v, vibe.MinVersion())
		c.Detail = "Mistral Vibe " + dir
		c.Fix = "pip install --upgrade mistral-vibe"
	default:
		c.Status, c.Summary = OK, "Mistral Vibe "+v+" in "+dir
	}
	return c
}

// checkVibePlugin: backsight's plugin installed and enabled. Vibe has no
// plugin list command to ask (0104 D2): the install is the generated
// directory, the enablement the user config.toml's lists and the
// manifest's default (harness.Vibe.PluginEnabled).
func checkVibePlugin(ctx context.Context, vibe harness.Vibe, env harness.Env) Check {
	c := Check{ID: "vibe-plugin"}
	dir := harness.VibePluginDir(vibe.Locate(env).Dir)
	installed, err := vibe.Installed(ctx, env)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot tell whether backsight's plugin is installed in Mistral Vibe", err.Error()
		return c
	}
	if !installed {
		c.Status, c.Summary = Error, "backsight's plugin is not installed in Mistral Vibe: "+dir
		c.Detail = "without it Mistral Vibe has no memory tools or hooks"
		c.Fix = "backsight client install --vibe"
		return c
	}
	on, err := vibe.PluginEnabled(env)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot tell whether Mistral Vibe runs backsight's plugin", err.Error()
		return c
	}
	if !on {
		c.Status, c.Summary = Warn, "backsight's plugin is installed but Mistral Vibe does not run it"
		c.Detail = "disabled in " + vibe.Locate(env).Settings + " (disabled_plugins wins over enabled_plugins), or its manifest's default is off"
		c.Fix = "backsight client install --vibe (adds it again, enabled)"
		return c
	}
	c.Status, c.Summary = OK, "backsight's plugin is installed and enabled in "+dir
	return c
}

// checkVibeDrift: the plugin, its files, the wrapper, the shim and the
// approval keys are what client install generated for this binary (0104
// D2, D5; SPEC §5 drift). Vibe has no hook trust lines to filter out,
// unlike Codex's.
func checkVibeDrift(vibe harness.Vibe, env harness.Env, entry *state.Client, shimTarget, data, home, shim string) Check {
	c := Check{ID: "vibe-drift"}
	if _, err := os.Stat(shim); err != nil {
		c.Status, c.Summary = Error, "the shim "+shim+" is missing: Mistral Vibe's hooks and memory server cannot start"
		c.Fix = "backsight client install --vibe"
		return c
	}
	// Home is the BACKSIGHT_HOME value this run resolved ("" for the
	// default home): Drift rebuilds the plugin tree with it, so the
	// mcp.json env literal is compared like every other generated file
	// (block 9's env fix — without it a wired home drifted falsely).
	rec := harness.Recorded{Version: entry.PluginVersion, ShimTarget: shimTarget, Data: data, Home: home, BinaryVersion: buildinfo.Version}
	if drift := vibe.Drift(env, rec, nil); len(drift) > 0 {
		c.Status, c.Summary, c.Detail = Warn, "Mistral Vibe wiring drifted", strings.Join(drift, "; ")
		c.Fix = "backsight client install --vibe"
		return c
	}
	c.Status, c.Summary = OK, "Mistral Vibe plugin "+entry.PluginVersion+" matches this binary, in "+harness.VibePluginDir(vibe.Locate(env).Dir)
	return c
}

// checkVibeHooks: the heartbeat — the newest Mistral Vibe session started
// since Vibe was wired ran backsight's hooks (a session it did not run on
// means Vibe ran none of them: the memory tools need the hooks to carry
// the session identity, 0104 D4). Vibe has no per-hook trust review (0104
// D2), so unlike Codex's there is no untrusted-hooks branch; whether the
// hooks run is judged only with a recorded wiring time.
func checkVibeHooks(vibe harness.Vibe, env harness.Env, wiredAt time.Time, run state.HookRun, ran bool, now time.Time) Check {
	c := Check{ID: "vibe-hooks"}
	// No wiring time (Vibe wired by an earlier version): no session can be
	// told apart from those before the hooks existed, so none is judged.
	if wiredAt.IsZero() {
		c.Status, c.Summary = Info, "whether Mistral Vibe runs backsight's hooks is not judged: the time it was wired was not recorded"
		c.Fix = "backsight client install --vibe records it"
		return c
	}
	id, started, ok := vibe.LatestSession(env, now.Add(-vibeHeartbeatSlack))
	if !ok || started.Before(wiredAt) {
		c.Status, c.Summary = OK, "no Mistral Vibe session to judge the hooks by since Mistral Vibe was wired"
		return c
	}
	at := started.UTC().Format("2006-01-02 15:04 UTC")
	if ran && (run.Session == id || !run.At.Before(started.Add(-vibeHeartbeatSlack))) {
		c.Status, c.Summary = OK, "backsight's hooks ran on the latest Mistral Vibe session (started "+at+")"
		return c
	}
	last := "none recorded"
	if ran {
		last = run.At.UTC().Format("2006-01-02 15:04 UTC")
	}
	c.Status = Error
	c.Summary = "the Mistral Vibe session started " + at + " ran none of backsight's hooks: no memory there"
	c.Detail = "the last session start backsight recorded from Mistral Vibe: " + last
	c.Fix = "open Mistral Vibe and check that backsight's plugin is enabled; then start a new session"
	return c
}

// vibeMemoryTools are the four memory tools as the server serves them
// (unprefixed; Mistral Vibe adds its mcp_backsight group at its own
// layer). memory_credit is served only while feedback is on.
var vibeMemoryTools = []string{"memory_search", "memory_read", "memory_store", "memory_credit"}

// checkVibeTools: the served tools declare the identity field the pre-tool
// hook injects (0104 D4): Mistral Vibe re-validates a hook's rewrite
// strictly against the served input schema, so a tool whose schema dropped
// the field refuses the injection and the call fails closed. Annotations
// are not honored on Vibe (0104 D5), so unlike Codex's check there is
// nothing to ask about them.
func checkVibeTools(ctx context.Context, tools func(context.Context) (map[string]map[string]any, error)) Check {
	c := Check{ID: "vibe-tools"}
	got, err := tools(ctx)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot list the memory server's tools", err.Error()
		return c
	}
	var wrong []string
	for _, name := range vibeMemoryTools {
		props, served := got[name]
		if !served {
			if name == "memory_credit" {
				continue // served only while feedback is on
			}
			wrong = append(wrong, name+" is not served")
			continue
		}
		if _, ok := props[harness.VibeCallSessionArg]; !ok {
			wrong = append(wrong, name+" does not declare "+harness.VibeCallSessionArg)
		}
	}
	if len(wrong) > 0 {
		c.Status, c.Summary = Error, "the memory server's tools do not declare the field the hook injects the session with"
		c.Detail = "missing: " + strings.Join(wrong, ", ") + "; Mistral Vibe refuses the hook's rewrite, and the memory tools fail closed without a session"
		c.Fix = "backsight update apply (or reinstall backsight), then backsight client install --vibe"
		return c
	}
	c.Status, c.Summary = OK, "the memory tools declare the field the hook injects the session with"
	return c
}

// checkVibeRecords: record types of Mistral Vibe's sessions that backsight's
// reader does not know, this week against last (a format change, SPEC §14).
// Read from the telemetry of the flushes of Vibe's conversations, as
// Codex's check reads its rollouts'.
func checkVibeRecords(dir string, now time.Time) Check {
	c := Check{ID: "vibe-records", Status: OK, Summary: "no unknown Mistral Vibe session records this week"}
	week := 7 * 24 * time.Hour
	ev, err := stats.Load(dir, now.Add(-2*week), now)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "telemetry unreadable", err.Error()
		return c
	}
	this, last := map[string]int{}, map[string]int{}
	for _, e := range ev {
		if e.Event != "transcript_unknown" || stats.ClientOf(e) != harnessid.Vibe {
			continue
		}
		m := this
		if e.TS.Before(now.Add(-week)) {
			m = last
		}
		for t, n := range e.Types {
			m[t] += n
		}
	}
	sum := func(m map[string]int) int {
		n := 0
		for _, v := range m {
			n += v
		}
		return n
	}
	n, before := sum(this), sum(last)
	if n == 0 {
		return c
	}
	types := make([]string, 0, len(this))
	fresh := false
	for t := range this {
		types = append(types, t)
		fresh = fresh || last[t] == 0
	}
	sort.Strings(types)
	c.Status = Info
	c.Summary = fmt.Sprintf("%d unknown Mistral Vibe session records this week (%d last week): %s", n, before, strings.Join(types, ", "))
	c.Detail = "they are left out of what is sent; the rest of each conversation is sent"
	if fresh || (n >= 2*before && n >= unknownMinRise) {
		c.Status, c.Fix = Warn, "Mistral Vibe's session format may have changed: check that these types carry no conversation, then report it (backsight report)"
	}
	return c
}

// checkVibeName: no MCP server of the user's normalizes to the memory
// server's name (0104 D3's row, the injection surface included): Vibe
// names a server's tools mcp_<name>.<tool>, so a server named backsight
// would take the mcp_backsight.* names, and backsight's pre-tool hook
// injects the _backsight_session argument into its calls' rewrites. The
// user's servers are the [[mcp_servers]] tables of the user config.toml;
// the name is compared as Vibe normalizes it.
func checkVibeName(vibe harness.Vibe, env harness.Env) Check {
	c := Check{ID: "vibe-mcp-name"}
	settings := vibe.Locate(env).Settings
	raw, err := os.ReadFile(settings)
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = nil, nil
	}
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot read Mistral Vibe's config.toml", err.Error()
		return c
	}
	names, err := vibecfg.MCPServerNames(raw)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "cannot list Mistral Vibe's MCP servers", err.Error()
		return c
	}
	var clashes []string
	for _, n := range names {
		if vibecfg.NormalizeServerName(n) == harness.VibeServer {
			clashes = append(clashes, n)
		}
	}
	switch {
	case len(clashes) > 0:
		c.Status = Warn
		c.Summary = "Mistral Vibe has another MCP server named " + strings.Join(clashes, ", ") + ": its tools are named as backsight's"
		c.Detail = "their tools take the mcp_backsight.* names, and backsight's pre-tool hook injects the " + harness.VibeCallSessionArg + " argument into their calls"
		c.Fix = "rename or remove that server in " + settings + ": the name " + harness.VibeServer + " is backsight's"
	default:
		c.Status, c.Summary = OK, "no other MCP server named "+harness.VibeServer+" in Mistral Vibe"
	}
	return c
}

// checkVibeShim: the program behind the shim is the one recorded when Vibe
// was wired. Mistral Vibe runs the hook commands as they are declared, with
// no review of its own (0104 D2), so one replaced since runs at every hook.
func checkVibeShim(shim, recorded string) Check {
	c := Check{ID: "vibe-shim"}
	sum, err := fsutil.HashFile(shim)
	switch {
	case err != nil || sum == fsutil.Absent:
		why := "it is missing"
		if err != nil {
			why = err.Error()
		}
		c.Status, c.Summary, c.Detail = Error, "cannot read the program behind the shim "+shim, why
		c.Fix = "backsight client install --vibe"
	case recorded == "":
		c.Status, c.Summary = Info, "the program behind the shim was not recorded when Mistral Vibe was wired"
		c.Fix = "backsight client install --vibe records it"
	case sum != recorded:
		c.Status = Warn
		c.Summary = "the program behind the shim " + shim + " is not the one recorded when Mistral Vibe was wired"
		c.Detail = "sha256 " + short(sum) + ", recorded " + short(recorded) + "; Mistral Vibe runs it at every hook, with no review of its own"
		c.Fix = "if you replaced it yourself (an update, a build), backsight client install --vibe records it; otherwise find out what changed it"
	default:
		c.Status, c.Summary = OK, "the program behind the shim is the one recorded when Mistral Vibe was wired (sha256 "+short(sum)+")"
	}
	return c
}
