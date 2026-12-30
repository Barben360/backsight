package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

type searchArgs struct {
	Queries  []string `json:"queries" jsonschema:"1-4 short keyword queries"`
	Projects []string `json:"projects,omitempty" jsonschema:"other projects to search fully, exact names as listed at session start; unnamed, a project is reached only by a strong match"`
	Scope    string   `json:"scope,omitempty" jsonschema:"auto (current project, transverse, related projects and the whole memory; default) or all (the whole memory only)"`
	Limit    int      `json:"limit,omitempty" jsonschema:"most new memories returned (default 20)"`
	MinScore *float64 `json:"min_score,omitempty" jsonschema:"relevance floor (default 0.4); lower it to widen"`
	// Session is the hook-injected identity (0104 D4): declared so the
	// runtime's strict re-validation of hook rewrites accepts the
	// field; the server reads it from the raw arguments, not from here.
	// It carries no served description: the static context's cap is
	// ruled (0103) and four descriptions would break it, and D4 rules
	// the declaration, not a wording.
	Session string `json:"_backsight_session,omitempty"`
}

type readArgs struct {
	ID      string `json:"id" jsonschema:"the memory id shown by memory_search, or the short id (first 8 characters) of a memory shown in this session"`
	Session string `json:"_backsight_session,omitempty"`
}

type storeArgs struct {
	Kind    string `json:"kind" jsonschema:"decision, correction, convention, pitfall, state or lesson"`
	Text    string `json:"text" jsonschema:"1-3 sentences: the fact, why, absolute dates (2026-10-24, never \"today\")"`
	Project string `json:"project,omitempty" jsonschema:"default: the current project; \"transverse\" only for a user-wide rule (it reaches every project)"`
	Session string `json:"_backsight_session,omitempty"`
}

type creditArgs struct {
	IDs        []string `json:"ids,omitempty" jsonschema:"1-10 memory ids, full or their first 8 characters; none with verdict none"`
	Verdict    string   `json:"verdict,omitempty" jsonschema:"used (default), confirmed, none, wrong or outdated"`
	Correction string   `json:"correction,omitempty" jsonschema:"with wrong or outdated: 1-3 sentences, as for memory_store"`
	Evidence   string   `json:"evidence,omitempty" jsonschema:"with wrong or outdated: at most 300 characters"`
	Session    string   `json:"_backsight_session,omitempty"`
}

// live is the session and project of the Claude Code session this server
// belongs to, from the record its hooks keep under its parent pid
// (decision 0056), else, when Claude Code's process tree does not pair
// them (decision 0080), from the record they keep under the session id
// Claude Code gave this server; and how it was found: "record", "session"
// (by the session id), "stale" (written before the parent started: a
// reused pid, a previous run) or "none". Without a current record, the
// start directory and no session.
//
// A harness that keeps no by-pid pairing (Codex) names each call's session
// in the call itself (forCall): see liveOfCall.
//
// Its project is read through projects.aliases: a record written before a
// fold names the folded project (decision 0098).
func (d mcpDeps) live() (session.Live, string) {
	l, found := d.liveRecord()
	l.Project = d.cfg.Projects.Canonical(l.Project)
	return l, found
}

// liveRecord is live, its project as recorded.
func (d mcpDeps) liveRecord() (session.Live, string) {
	found := "none"
	current := func(l session.Live) bool { return d.parentStart.IsZero() || !l.At.Before(d.parentStart) }
	if !d.harnessOf().PairsByPID() {
		return d.liveOfCall(current)
	}
	if d.parentPID > 1 {
		if l, ok := session.ReadLive(d.dirs.SessionsDir(), d.parentPID); ok {
			if current(l) {
				return l, "record"
			}
			found = "stale"
		}
	}
	if l, ok := session.ReadLiveSession(d.dirs.SessionsDir(), d.sessionID); ok {
		if current(l) {
			return l, "session"
		}
		found = "stale"
	}
	cwd, _ := os.Getwd()
	return session.Live{Cwd: cwd, Project: d.current}, found
}

// liveOfCall is live for a harness that names each call's session in the
// call (0085 D4, Codex): the session is the call's own, d.sessionID, never
// one of this process (a server may serve several sessions at once). With
// that session's hook record current, the record: "call"; without one (its
// hooks have not run, or not since this server's parent started), the
// session in the call's directory (callDir): "unrecorded"; a call naming
// no session has none, in the call's directory too: "none".
func (d mcpDeps) liveOfCall(current func(session.Live) bool) (session.Live, string) {
	cwd, proj := d.callDir()
	if !session.ValidID(d.sessionID) {
		return session.Live{Cwd: cwd, Project: proj}, "none"
	}
	if l, ok := session.ReadLiveSession(d.dirs.SessionsDir(), d.sessionID); ok && current(l) {
		return l, "call"
	}
	return session.Live{SessionID: d.sessionID, Cwd: cwd, Project: proj}, "unrecorded"
}

// callDir is the directory and project of a call no hook record places:
// the server's start directory when the call's turn works there or names
// no workspace, else the turn's first workspace (on a shared process the
// start directory may be another chat's).
func (d mcpDeps) callDir() (string, string) {
	cwd, _ := os.Getwd()
	if len(d.callDirs) == 0 || slices.Contains(d.callDirs, cwd) {
		return cwd, d.current
	}
	dir := d.callDirs[0]
	return dir, resolverFor(d.home, d.cfg).Project(dir)
}

// paired: live found this server's session, by its parent pid or by the
// session id. The id is the one of the session the server was spawned
// for: after a /clear it names the previous one. Only what is bounded to
// that session's own shows takes it (memory_credit, memory_read's short
// ids); a pause and the recall audit trust the pid record alone. A session
// a call names itself (Codex: "call", "unrecorded") is that call's: paired.
func paired(found string) bool {
	return found == "record" || found == "session" || found == "call" || found == "unrecorded"
}

// ownSession: live's session is certainly the one this call runs in (the
// pid record, or the call's own), so its pause alone applies to the call.
func ownSession(found string) bool {
	return found == "record" || found == "call" || found == "unrecorded"
}

// hookRecorded: live comes from a current hook record of the call's own
// session, which gives its directory, project and turn (the recall audit).
func hookRecorded(found string) bool { return found == "record" || found == "call" }

// placed: live comes from a current hook record, whose project is the
// session's own.
func placed(found string) bool { return hookRecorded(found) || found == "session" }

// noCallSession is memory_credit's refusal of a call naming no session,
// under a harness that names it per call: calling again cannot help.
const noCallSession = "memory session unknown: this call names no session, so the memories shown in it cannot be checked; nothing was credited"

// noCallSessionStore is memory_store's refusal of a call naming no session,
// under a harness that names it per call.
const noCallSessionStore = retain.RefusedNoSession

// callDirsRefusal refuses a note when no current hook record of the call's
// session places it (found other than "record" or "call") and a directory
// the call's turn works in is excluded from memory: checkNote looks at one
// directory only, and on a shared process the server's own may be another
// chat's. Claude Code's calls name no directories: nothing to refuse.
func (d mcpDeps) callDirsRefusal(cfg config.Config, found string) error {
	if hookRecorded(found) {
		return nil
	}
	res := resolverFor(d.home, cfg)
	for _, dir := range d.callDirs {
		if out, why := res.OptedOut(dir, cfg.Privacy.ExcludePaths); out {
			return refuse(telemetry.StoreReasonExcluded, &output.Error{Code: output.Blocked, Message: fmt.Sprintf(retain.RefusedTurnDir, why)})
		}
	}
	return nil
}

// freshPrivacy is the server's config with the privacy and components
// sections and feedback.cross_project_retire read again: a pause
// --project, an opt-out or a narrower retirement scope taken during the
// session applies to the next store or verdict, not to the next session.
// An unreadable config keeps the one the server started with.
func (d mcpDeps) freshPrivacy() config.Config {
	cfg := d.cfg
	if fresh, _, err := loadServerConfig(); err == nil {
		cfg.Privacy, cfg.Components = fresh.Privacy, fresh.Components
		cfg.Feedback.CrossProjectRetire = fresh.Feedback.CrossProjectRetire
	}
	return cfg
}

// mcpKey holds what carries the API key for the server's whole life. A
// `server token --rotate` on this host gives secrets.toml a new key (hooks
// and jobs read it on each run): a tool call the server refuses reads it
// again and, when it changed, is tried once more with it. Only for the
// server this process loaded (cfg, read after generation): a key never
// goes to an address it was not loaded for.
type mcpKey struct {
	mu         sync.Mutex
	dirs       paths.Dirs
	home       string
	cfg        config.Config
	generation int
	sec        config.Secrets
	engine     *recall.Engine
}

func (k *mcpKey) get() (config.Secrets, *recall.Engine) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sec, k.engine
}

// refresh follows secrets.toml after the server refused used, the key of
// the refused call, and says whether to try the call again: the key
// changed, now or in a concurrent call. An unchanged key: no retry. Nor
// once config.toml names another server or bank, or connect raised the
// sends generation, since this process loaded them: the key secrets.toml
// holds then is another server's, never sent to this one's address.
func (k *mcpKey) refresh(used string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.sec.APIKey != used {
		return true
	}
	if !k.sameServer() {
		return false
	}
	mcpKeyBetweenReads()
	sec, err := config.LoadSecrets(k.dirs.SecretsFile())
	if err != nil || sec.APIKey == "" || sec.APIKey == used || !k.sameServer() {
		return false
	}
	eng, err := newEngine(k.cfg, sec)
	if err != nil {
		return false
	}
	k.sec, k.engine = sec, eng
	return true
}

// sameServer: the sends generation and config.toml's server and bank are
// still the ones this process loaded. refresh asks before and after
// reading secrets.toml: a connect in between (one to the same server
// raises no generation) may have written another address and its key.
func (k *mcpKey) sameServer() bool {
	gen := sendsGeneration(k.dirs)
	cfg, err := config.Load(k.dirs.ConfigFile(), k.dirs, k.home)
	return err == nil && gen == k.generation && cfg.Server.URL == k.cfg.Server.URL && cfg.Server.Bank == k.cfg.Server.Bank
}

// mcpKeyBetweenReads runs between refresh's first look and its read of
// secrets.toml. A variable for tests.
var mcpKeyBetweenReads = func() {}

func unauthorized(err error) bool {
	var apiErr *hindsight.APIError
	return errors.As(err, &apiErr) && apiErr.Kind == hindsight.Unauthorized
}

// refused: every scope of r that failed was refused the key, and one did.
func refused(r recall.Result) bool {
	seen := false
	for _, m := range r.Scopes {
		if !m.OK && !m.Unauthorized {
			return false
		}
		seen = seen || m.Unauthorized
	}
	return seen
}

// mcpDeps is what the tools need, resolved once per server; sec and
// engine are the start's, which mcpKey follows.
type mcpDeps struct {
	dirs        paths.Dirs
	home        string
	cfg         config.Config
	sec         config.Secrets
	engine      *recall.Engine
	current     string
	tw          *telemetry.Writer
	parentPID   int       // the Claude Code process that started this server
	parentStart time.Time // when it started; zero when the system cannot tell
	generation  int       // the sends generation, read before cfg (sendsGeneration)
	// sessionID is the session the harness started this server for
	// (Claude Code's CLAUDE_CODE_SESSION_ID), the fallback key when no
	// record is under parentPID; "" when not given. A call that names its
	// own session replaces it for that call (forCall).
	sessionID string
	// readOnly: memory_search and memory_read only, nothing written
	// (`mcp --read-only`, decision 0099 §2; tw discards).
	readOnly bool
	// adapter is the harness that started this server (nil: Claude
	// Code's); getenv the server's environment, which the adapter reads
	// for each call's session (nil: none).
	adapter harness.Adapter
	getenv  func(string) string
	// callDirs are the directories this call's turn works in, when its
	// harness names them (harness.CallDirs); set by forCall.
	callDirs []string
}

// harnessOf is the harness that started this server, Claude Code's when
// none was named.
func (d mcpDeps) harnessOf() harness.Adapter {
	if d.adapter == nil {
		return harness.Default()
	}
	return d.adapter
}

// forCall is d for one tool call: the session the harness names for it
// (its _meta, or the server's environment) replaces the server's, so a
// server shared by several sessions files each call under its own. A
// harness that keeps no by-pid pairing (Codex) names it in each call or
// not at all: nothing of the server's stands in for a call naming none
// (0085 D4). d is a copy: nothing of one call reaches another. Its
// telemetry names the call's session (callTelemetry).
func (d mcpDeps) forCall(req *mcp.CallToolRequest) mcpDeps {
	// A fold made or undone since this server started applies to the call.
	if fresh, _, err := loadServerConfig(); err == nil {
		d.cfg.Projects.Aliases = fresh.Projects.Aliases
	}
	a := d.harnessOf()
	var meta, args map[string]any
	if req != nil && req.Params != nil {
		meta = req.Params.GetMeta()
		// The call's arguments, backsight's hook-injected identity
		// channel (0104 D4): raw JSON on the wire, nil when absent or
		// not an object — the adapter then names no session and the
		// call fails closed where the session matters.
		if len(req.Params.Arguments) > 0 {
			_ = json.Unmarshal(req.Params.Arguments, &args)
		}
	}
	s := a.MCPCallSession(meta, args, d.getenv)
	if !a.PairsByPID() {
		d.sessionID = s
		d.callDirs = nil
		if cd, ok := a.(harness.CallDirs); ok {
			d.callDirs = cd.MCPCallDirs(meta)
		}
		return d.callTelemetry()
	}
	if s != "" {
		d.sessionID = s
	}
	return d.callTelemetry()
}

// callTelemetry is d whose telemetry names the call's session, the one a
// note of the call names (noteSession): the server's writer is built once,
// before any call, and names none, so a refused store and the call that
// stored it again could not be tied otherwise.
func (d mcpDeps) callTelemetry() mcpDeps {
	l, _ := d.live()
	d.tw = d.tw.ForSession(noteSession(l.SessionID, d.sessionID))
	return d
}

// readOnlyRefusal refuses a call to the read-only server whose scope is
// kept out of memory, as `backsight recall` does: the directory it works
// in, or a project it names. The privacy settings are read again at each
// call. The full server serves the user's own sessions, which read the
// memory wherever they run: nil.
func (d mcpDeps) readOnlyRefusal(cwd string, projects []string) error {
	if !d.readOnly {
		return nil
	}
	cfg := d.freshPrivacy()
	res := resolverFor(d.home, cfg)
	if out, _ := res.OptedOut(cwd, cfg.Privacy.ExcludePaths); out {
		return errors.New("this directory is excluded from memory on this PC: not searched")
	}
	// The directory's own project was judged by its directory just now, as
	// memory_store does; any other scope read, by its name: the one an
	// alias folds the directory's project into, or one asked for, read
	// through the aliases and refused when either name is kept out (a fold
	// opens nothing).
	own := project.New(d.home, cfg.Projects.Transverse).Project(cwd)
	scopes := []string{res.Project(cwd)}
	for _, p := range projects {
		p = strings.TrimSpace(p)
		scopes = append(scopes, p, canonicalProject(cfg, p))
	}
	for _, p := range scopes {
		if p == own {
			continue
		}
		if err := nameRefusal(d.dirs, cfg, res, p); err != nil {
			return err
		}
	}
	return nil
}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func errorResult(s string) *mcp.CallToolResult {
	r := textResult(s)
	r.IsError = true
	return r
}

// closedWorldWrite are the hints of a tool that writes to the memory only:
// it adds (a note, a credit; a retirement is undone with restore), and
// reaches nothing outside backsight's own server. Codex runs a tool so
// hinted without asking, in codex exec too, where it denies one without
// hints (0085 D6); Claude Code's own permission rule stays what it is,
// whatever the hints (SPEC §5).
func closedWorldWrite() *mcp.ToolAnnotations {
	no := false
	return &mcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no}
}

// newMCPServer builds the memory server (SPEC §7).
func newMCPServer(deps mcpDeps) *mcp.Server {
	guide := instructions.For(deps.cfg.Feedback.Enabled).ShortGuide
	if deps.readOnly {
		guide = instructions.ShortGuideReadOnly
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "memory", Version: buildinfo.Version}, &mcp.ServerOptions{Instructions: guide})
	key := &mcpKey{dirs: deps.dirs, home: deps.home, cfg: deps.cfg, generation: deps.generation, sec: deps.sec, engine: deps.engine}
	mcp.AddTool(s, &mcp.Tool{Name: "memory_search", Description: instructions.SearchDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, a searchArgs) (*mcp.CallToolResult, any, error) {
			deps := deps.forCall(req) // this call's session
			start := time.Now()
			if !deps.cfg.Components.Read {
				return errorResult("components.read is off in config.toml: search with the other integration"), nil, nil
			}
			if len(a.Queries) == 0 || len(a.Queries) > maxQueries {
				return errorResult("queries: give 1 to 4 short keyword queries"), nil, nil
			}
			if a.Scope != "" && a.Scope != "auto" && a.Scope != "all" {
				return errorResult(`scope: "auto" or "all"`), nil, nil
			}
			limit, minScore := a.Limit, searchMinScore
			if limit <= 0 {
				limit = searchLimit
			}
			if a.MinScore != nil {
				minScore = *a.MinScore
			}
			live, found := deps.live()
			if err := deps.readOnlyRefusal(live.Cwd, a.Projects); err != nil {
				return errorResult(err.Error()), nil, nil
			}
			// before the search: these take no place in its limit
			events := sync.OnceValues(func() ([]feedback.Event, error) { return sessionJournal(deps.dirs, live.SessionID) })
			shown := deps.shownWhole(live, found, events)
			sec, eng := key.get()
			res := searchMemory(ctx, deps.dirs, deps.home, deps.cfg, deps.tw, eng, live.Project, live.Cwd, a.Queries, a.Projects, a.Scope == "all", limit, minScore, shown)
			if refused(res) && key.refresh(sec.APIKey) {
				_, eng = key.get()
				res = searchMemory(ctx, deps.dirs, deps.home, deps.cfg, deps.tw, eng, live.Project, live.Cwd, a.Queries, a.Projects, a.Scope == "all", limit, minScore, shown)
			}
			var text string
			if deps.readOnly {
				text = searchAnswer(res, shown, "") // no credit or citation asked of a harness's agent
			} else {
				end := instructions.For(deps.cfg.Feedback.Enabled).SearchEnd
				if len(res.Hits) > 0 && deps.firstSearchOfTurn(live, found, events) {
					end = instructions.FollowUpAsk + "\n" + end
				}
				text = searchAnswer(res, shown, end)
			}
			failed := len(res.Hits) == 0 && !scopesOK(res)
			if failed {
				text = "memory unavailable: " + scopeErrors(res)
			} else if note := unknownProjectsNote(deps.dirs, a.Projects); note != "" {
				text += note + "\n"
			}
			deps.tw.Emit(telemetry.Tool{Name: "memory_search", MS: int(time.Since(start).Milliseconds()), Hits: len(res.Hits), OK: scopesOK(res), Live: found,
				QueriesN: len(a.Queries), QueryHits: res.QueryHits, ResultChars: utf8.RuneCountInString(text)})
			if !deps.readOnly {
				deps.journalRecall(live, found, res)
			}
			if failed {
				return errorResult(text), nil, nil
			}
			return textResult(text), nil, nil
		})
	mcp.AddTool(s, &mcp.Tool{Name: "memory_read", Description: instructions.ReadDescription, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, a readArgs) (*mcp.CallToolResult, any, error) {
			deps := deps.forCall(req) // this call's session
			start := time.Now()
			if !deps.cfg.Components.Read {
				return errorResult("components.read is off in config.toml"), nil, nil
			}
			if live, _ := deps.live(); deps.readOnly {
				if err := deps.readOnlyRefusal(live.Cwd, nil); err != nil {
					return errorResult(err.Error()), nil, nil
				}
			}
			id := strings.TrimSpace(a.ID)
			if !memoryIDRE.MatchString(id) || strings.Contains(id, "..") {
				return errorResult("id: the memory id shown by memory_search"), nil, nil
			}
			id, err := deps.readID(id)
			if err != nil {
				return errorResult(err.Error()), nil, nil
			}
			sec, eng := key.get()
			m, err := eng.Client.GetMemory(ctx, deps.cfg.Server.Bank, id)
			if unauthorized(err) && key.refresh(sec.APIKey) {
				_, eng = key.get()
				m, err = eng.Client.GetMemory(ctx, deps.cfg.Server.Bank, id)
			}
			var apiErr *hindsight.APIError
			var text string
			switch {
			case errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound:
				text = "no memory " + a.ID
			case err != nil:
				text = "memory unavailable: " + err.Error()
			default:
				text = readWithLinks(deps.dirs, m)
			}
			deps.tw.Emit(telemetry.Tool{Name: "memory_read", MS: int(time.Since(start).Milliseconds()), Hits: map[bool]int{true: 1}[err == nil], OK: err == nil, ResultChars: utf8.RuneCountInString(text)})
			if err != nil {
				return errorResult(text), nil, nil
			}
			return textResult(text), nil, nil
		})
	if deps.readOnly {
		return s // memory_store and memory_credit write
	}
	mcp.AddTool(s, &mcp.Tool{Name: "memory_store", Description: instructions.StoreDescription, Annotations: closedWorldWrite()},
		func(ctx context.Context, req *mcp.CallToolRequest, a storeArgs) (*mcp.CallToolResult, any, error) {
			deps := deps.forCall(req) // this call's session
			start := time.Now()
			// Refusals first: nothing leaves the machine for a refused note.
			live, found := deps.live()
			cfg := deps.freshPrivacy()
			named := a.Project
			if named == "" && !placed(found) && live.Project != resolverFor(deps.home, cfg).Project(live.Cwd) {
				named = live.Project // the server's own (BACKSIGHT_PROJECT): no hook record says it is the session's
			}
			err := checkNote(deps.dirs, deps.home, cfg, live.SessionID, live.Cwd, a.Kind, named, noteText, a.Text)
			if err == nil {
				err = deps.callDirsRefusal(cfg, found)
			}
			if err == nil && found == "none" && !deps.harnessOf().PairsByPID() {
				// A call naming no valid session (Codex) cannot be checked
				// against its chat's pause or directory: refused outright.
				err = refuse(telemetry.StoreReasonNoSession, &output.Error{Code: output.Blocked, Message: noCallSessionStore})
			}
			if err == nil && !ownSession(found) && session.AnyPaused(deps.dirs.SessionsDir(), 48*time.Hour) {
				// Without its session this server cannot honour a pause:
				// while one is on, it fails closed. A pairing by the
				// session id is no proof either: the id is the one Claude
				// Code gave at spawn, and after a /clear the session that
				// runs (and may be paused) is another. Under a harness naming
				// each call's session (Codex), the call named none.
				why := "no current hook record"
				if !deps.harnessOf().PairsByPID() {
					why = "the call names no session"
				}
				err = refuse(telemetry.StoreReasonPauseOpen, fmt.Errorf(retain.RefusedPauseUnknown, why))
			}
			var proj string
			if err == nil {
				proj, err = noteTarget(deps.cfg, a.Project, live.Project, mcpProjectArg)
			}
			if err != nil {
				deps.tw.Emit(storeEvent(a.Kind, storeResult{}, false, err))
				deps.tw.Emit(telemetry.Tool{Name: "memory_store", MS: int(time.Since(start).Milliseconds()), Live: found, ResultChars: utf8.RuneCountInString(err.Error())})
				return errorResult(err.Error()), nil, nil
			}
			// What this fact updates or repeats, before it is stored (SPEC §7).
			// A refused key is followed here, before the note is queued: the
			// store itself is never sent twice.
			sec, eng := key.get()
			bar, limit := deps.cfg.Recall.StoreSimilarMinScore, 1
			if noteKind(a.Kind) == "correction" {
				// The memory a correction replaces is often worded
				// otherwise: a lower bar, and two, so it can be reported
				// outdated and retired (issue 317).
				bar, limit = deps.cfg.Recall.StoreCorrectionMinScore, storeCorrectionHits
			}
			q := recall.Query{Queries: []string{a.Text}, Current: proj, MinScore: bar, Limit: limit}
			similar := eng.Search(ctx, q)
			if refused(similar) && key.refresh(sec.APIKey) {
				sec, eng = key.get()
				similar = eng.Search(ctx, q)
			}
			res, err := storeNote(ctx, deps.dirs, deps.home, cfg, sec, deps.generation, noteSession(live.SessionID, deps.sessionID), live.Cwd, a.Kind, cmp.Or(a.Project, proj), a.Text, noteOptions{checked: true, byDefault: a.Project == "", projectArg: mcpProjectArg})
			deps.tw.Emit(storeEvent(a.Kind, res, false, err))
			var text string
			if res.Document == "" {
				text = err.Error()
			} else {
				text = storeReply(res, err, similar.Hits, bar, limit, deps.cfg.Feedback.Enabled)
			}
			deps.tw.Emit(telemetry.Tool{Name: "memory_store", MS: int(time.Since(start).Milliseconds()), Hits: len(similar.Hits), OK: err == nil, Live: found, ResultChars: utf8.RuneCountInString(text)})
			if res.Document == "" {
				return errorResult(text), nil, nil
			}
			return textResult(text), nil, nil
		})
	if deps.cfg.Feedback.Enabled {
		mcp.AddTool(s, &mcp.Tool{Name: "memory_credit", Description: instructions.CreditDescription, Annotations: closedWorldWrite()},
			func(ctx context.Context, req *mcp.CallToolRequest, a creditArgs) (*mcp.CallToolResult, any, error) {
				deps := deps.forCall(req) // this call's session
				verdict := a.Verdict
				if verdict == "" {
					verdict = "used"
				}
				text, err := deps.credit(ctx, key, verdict, a)
				if !slices.Contains([]string{"used", "confirmed", "none", "wrong", "outdated"}, verdict) {
					verdict = "invalid" // telemetry holds enums, never what the agent typed
				}
				// A Sources: answer reports nothing yet: the call naming the
				// facts counts the report, once (its retire event counts sources).
				if err != nil || !strings.HasPrefix(text, creditSourcesPrefix) {
					deps.tw.Emit(telemetry.Credit{Verdict: verdict, IDs: len(a.IDs), OK: err == nil})
				}
				if err != nil {
					if refusalReason(err) == telemetry.StoreReasonSecret { // refused before storeNote, which records the others
						deps.tw.Emit(storeEvent("correction", storeResult{}, true, err))
					}
					return errorResult(err.Error()), nil, nil
				}
				return textResult(text), nil, nil
			})
	}
	return s
}

// memory_credit's accepted answers start with these: the PostToolUse hook
// journals a credit only behind one of them. A used or confirmed answer is
// its lines to print (instructions.CreditLinePrefix,
// instructions.ConfirmedLinePrefix); an older server's started with
// creditUsedPrefix or creditConfirmedPrefix, which the hook still reads.
const (
	creditUsedPrefix      = "Credited."
	creditNonePrefix      = "Noted:"
	creditConfirmedPrefix = "Confirmed."
	maxCreditIDs          = 10
	maxEvidence           = 300 // characters
)

// credit is memory_credit's answer: for used and confirmed, the line to print, once
// every id resolves to one shown in this session (all or nothing); for
// none, a note; for wrong and outdated, the correction stored and the
// memories retired (correct). It journals no credit: the PostToolUse hook
// does, with the turn and the agent only hooks receive.
func (d mcpDeps) credit(ctx context.Context, key *mcpKey, verdict string, a creditArgs) (string, error) {
	refs := a.IDs
	switch verdict {
	case "used", "confirmed":
		if len(refs) == 0 || len(refs) > maxCreditIDs {
			return "", errors.New("ids: give 1 to 10 ids of memories shown in this session, or verdict none")
		}
		if verdict == "confirmed" {
			if strings.TrimSpace(a.Correction) != "" {
				return "", errors.New("correction: a confirmed memory needs none; to correct a memory use verdict wrong or outdated")
			}
			if strings.TrimSpace(a.Evidence) != "" {
				return "", errors.New("evidence: only with wrong or outdated; drop it")
			}
		}
	case "none":
		if len(refs) > 0 {
			return "", errors.New(`verdict none takes no ids: drop them, or credit them with verdict "used"`)
		}
	case "wrong", "outdated":
		if len(refs) == 0 || len(refs) > maxCreditIDs {
			return "", fmt.Errorf("ids: give 1 to 10 ids of memories shown in this session that are %s", verdict)
		}
		if strings.TrimSpace(a.Correction) == "" {
			return "", fmt.Errorf("correction: give the right fact, 1-3 sentences, with verdict %s", verdict)
		}
		// No evidence is judged once the ids resolve: a memory a store
		// answer showed needs none (decision 0096 §5).
		if n := utf8.RuneCountInString(strings.TrimSpace(a.Evidence)); n > maxEvidence {
			return "", evidenceRefusal(false)
		}
	default:
		return "", errors.New(`verdict: "used", "confirmed", "none", "wrong" or "outdated"`)
	}
	live, found := d.live()
	if !paired(found) {
		if !d.harnessOf().PairsByPID() {
			return "", errors.New(noCallSession)
		}
		return "", errors.New("memory session not ready: call memory_credit again")
	}
	if verdict == "none" {
		return creditNonePrefix + " no memory used.", nil
	}
	shown := shownInSession(d.dirs, live.SessionID)
	var ids, problems []string
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		id, err := feedback.Resolve(ref, shown)
		switch {
		case errors.Is(err, feedback.ErrUnknown):
			problems = append(problems, ref+": "+d.notShown(ref, live.SessionID))
		case err != nil:
			problems = append(problems, ref+": "+err.Error()+": give more of its id")
		case !slices.Contains(ids, id):
			ids = append(ids, id)
		}
	}
	if len(problems) > 0 {
		return "", errors.New(strings.Join(problems, "\n"))
	}
	owner := shownProjects(shown, live.Project)
	if verdict == "wrong" || verdict == "outdated" {
		for _, id := range ids {
			if feedback.IsBriefingPage(id) {
				return "", errors.New(id + ": a briefing page summarises memories and is not one: nothing is retired; " +
					"give the id of the memory it took the wrong fact from (memory_search finds it), or store the right fact with memory_store")
			}
		}
		if err := d.callDirsRefusal(d.freshPrivacy(), found); err != nil {
			return "", err
		}
		events, _ := sessionJournal(d.dirs, live.SessionID)
		stored := storeShown(events, live.SessionID)
		if strings.TrimSpace(a.Evidence) == "" {
			ev, ok := storedEvidence(ids, stored)
			if !ok {
				return "", evidenceRefusal(true)
			}
			a.Evidence = ev
		}
		return d.correct(ctx, key, live, verdict, a, ids, owner, stored)
	}
	// One line per project, in the order the ids were given.
	var order []string
	groups := map[string][]string{}
	for _, id := range ids {
		p := safeProject(owner(id))
		if groups[p] == nil {
			order = append(order, p)
		}
		groups[p] = append(groups[p], shortID(id))
	}
	// The answer is the lines to print, nothing else (issue 349): the tool's
	// description says so.
	lines := make([]string, 0, len(order))
	build := instructions.CreditLine
	if verdict == "confirmed" {
		build = instructions.ConfirmedLine
	}
	for _, p := range order {
		lines = append(lines, build(p, groups[p]))
	}
	return strings.Join(lines, "\n"), nil
}

// notShown says why memory_credit refuses ref, which no show of session
// sess resolves: printed under a hit of its fact (the hit to credit
// instead, and the whole id, since memory_read resolves a short one among
// the memories shown only), else perhaps still on its way (issue 479).
func (d mcpDeps) notShown(ref, sess string) string {
	st, _ := session.Store{Dir: d.dirs.SessionsDir()}.Load(sess)
	printed := make([]feedback.Show, 0, len(st.Collapsed))
	for id := range st.Collapsed {
		printed = append(printed, feedback.Show{ID: id})
	}
	id, err := feedback.Resolve(ref, printed)
	switch {
	case errors.Is(err, feedback.ErrAmbiguous):
		return "not shown, and matches several ids collapsed under a hit (same fact): give more of its id"
	case err != nil:
		return "not shown in this session, or its search result has not arrived yet: call again after the result"
	}
	hit := shortID(st.Collapsed[id])
	return fmt.Sprintf("collapsed under %s (same fact), not shown: credit %s, or memory_read %s first", hit, hit, id)
}

// evidenceRefusal refuses a wrong or outdated verdict's evidence; missing:
// none was given for a memory no memory_store answer showed.
func evidenceRefusal(missing bool) error {
	msg := fmt.Sprintf("evidence: give what in this session shows it, 1 to %d characters (the user's words, a file, a command output)", maxEvidence)
	if missing {
		msg += "; it can be left out only for memories a memory_store answer showed in this session"
	}
	return errors.New(msg)
}

// shownProjects is the project of each memory shown: the one its latest
// show names; a read names none (its show carries the session's), so it
// only fills in for an id that no other show named; else current.
func shownProjects(shown []feedback.Show, current string) func(id string) string {
	of := map[string]string{}
	for _, s := range shown {
		if s.Path != "read" {
			of[s.ID] = s.Project
		}
	}
	for _, s := range shown {
		if _, ok := of[s.ID]; !ok {
			of[s.ID] = s.Project
		}
	}
	return func(id string) string {
		if p := of[id]; p != "" {
			return p
		}
		return current
	}
}

// correct answers a wrong or outdated verdict on ids, each shown in this
// session: every guard first (each memory's project allowed, one project
// for the note, the correction and the evidence through the note checks
// and the note's project not excluded, the session's
// retirements under feedback.max_retirements, counting what will be
// retired or hidden), then the correction stored as a note naming the
// memories it replaces, then the retirement. An observation none of whose
// facts is named stops the call before anything is stored: its facts are
// listed for a second call. The correction and the evidence go into the
// note and the invalidation reason only, never the journal or telemetry.
// The note's text is the correction completed with each memory's old text
// and date (beforeClause); an outdated memory a store answer showed
// (stored) is answered with the Updated line (decision 0096 §5).
func (d mcpDeps) correct(ctx context.Context, key *mcpKey, live session.Live, verdict string, a creditArgs, ids []string, owner func(string) string, stored map[string]storedFact) (string, error) {
	cfg := d.freshPrivacy()
	resolver := resolverFor(d.home, cfg)
	// Near: the session's project, the transverse pool and the projects it
	// links (as memory_search scopes them). Another project's memory is
	// retired too with feedback.cross_project_retire (config.toml only),
	// else it is the user's to retire.
	linked := linkedProjects(d.dirs, cfg, resolver, live.Cwd, live.Project)
	// The server decides whose memory it is, never a line's text: a
	// search, a store or a Sources answer is journaled under the name it
	// shows (tagProject), which another project's name can share (decision
	// 0089). Each memory is read once, here, and classify reuses the read;
	// one the server cannot read keeps its journaled project.
	// Read only from the server this PC joined: another one answering at
	// the address, or a connect since, leaves the journaled projects, and
	// the checks below refuse the call anyway.
	read := d.memoryReader(ctx, key, ids)
	gated := otherServerRefusal(d.dirs, cfg) != nil || sendsGate(d.dirs, d.generation)() != nil
	if gated {
		read = func(string) (hindsight.MemoryDetail, error) { return hindsight.MemoryDetail{}, errors.New("not read") }
	}
	journaled := owner
	owner = func(id string) string {
		if m, err := read(id); err == nil {
			if p := recall.ProjectOf(m.Tags); p != "" {
				return p
			}
		}
		return journaled(id)
	}
	near := func(p string) bool { return p == live.Project || isPool(cfg, p) || slices.Contains(linked, p) }
	// A memory the server could not read has only its journaled name,
	// which another project's name may share: only one that is exactly a
	// near project's goes on, whatever cross_project_retire says (the
	// unread memory is then hidden on this PC).
	if !gated {
		var unconfirmed []string
		for _, id := range ids {
			if _, err := read(id); err != nil && !near(journaled(id)) {
				unconfirmed = append(unconfirmed, instructions.NotRetiredLine(safeProject(journaled(id)), id,
					"the memory server could not be read to confirm whose memory it is", true))
			}
		}
		if len(unconfirmed) > 0 {
			return "", errors.New("nothing stored: the memory server could not be read to confirm whose memory it is; the user can retire it with `backsight forget <id>`; " +
				printLines(unconfirmed) + "\n" + strings.Join(unconfirmed, "\n"))
		}
	}
	var projects, problems []string // projects: the memories', the pool as one
	for _, id := range ids {
		p := owner(id)
		if key := canonicalProject(cfg, p); !slices.Contains(projects, key) {
			projects = append(projects, key)
		}
		if !near(p) {
			problems = append(problems, instructions.NotRetiredLine(safeProject(p), id, "a memory of project "+safeProject(p)+", outside this session's project and the projects it links", true))
		}
	}
	if len(problems) > 0 && !cfg.Feedback.CrossProjectRetire {
		// Never how to lift the guard: the agent may be acting on injected
		// text; the docs tell the user (decision 0089).
		return "", errors.New("nothing stored: retiring another project's memory is off on this machine; the user can retire it with `backsight forget <id>`; " +
			printLines(problems) + "\n" + strings.Join(problems, "\n"))
	}
	// The note goes to the memories' project when they share one (the
	// pool when every one is transverse), so that the right fact reaches
	// the sessions that had the wrong one; memories of several near
	// projects: the session's. One note per project: several projects,
	// one of them not near, is one call per project.
	if len(problems) > 0 && len(projects) > 1 {
		names := make([]string, 0, len(projects))
		for _, p := range projects {
			names = append(names, safeProject(p))
		}
		slices.Sort(names)
		return "", errors.New("nothing stored: these memories belong to projects " + strings.Join(names, ", ") +
			": a correction is stored in the project of the memories it replaces, so call memory_credit once per project, each call with that project's ids")
	}
	proj := live.Project
	if len(projects) == 1 {
		proj = owner(ids[0])
	}
	correction, evidence := strings.TrimSpace(a.Correction), singleLine(a.Evidence)
	if err := checkNote(d.dirs, d.home, cfg, live.SessionID, live.Cwd, "correction", proj, correctionText, a.Correction); err != nil {
		return "", err
	}
	if err := secretRefusal(storedText{name: evidenceText, text: evidence, given: a.Evidence}); err != nil {
		return "", err
	}
	// Retiring writes to the server: not during maintenance (a restore
	// would undo it silently), never to another server than the joined one.
	if held := state.Inspect(d.dirs.MaintenanceLock()); held != nil {
		return "", heldRefusal(held)
	}
	if err := otherServerRefusal(d.dirs, cfg); err != nil {
		return "", err
	}
	// Nor to the server this process loaded once connect moved this PC
	// to another: the memories it would retire are not this PC's now.
	if err := sendsGate(d.dirs, d.generation)(); err != nil {
		return "", fmt.Errorf("%w: nothing was changed", d.joinedElsewhere(err))
	}
	// Each memory reported uses one slot, an observation one for all the
	// source facts it takes (issue 317). At the limit, a call none of
	// whose ids maps to a slot already used is refused before the server
	// is asked anything; any other is judged once the plan is known (a
	// fact named with its counted observation takes that slot). An
	// unreadable journal counts what it could read: a journal failure
	// never fails a tool call.
	events, _ := sessionJournal(d.dirs, live.SessionID)
	used, listed := feedback.RetiredSlots(events, live.SessionID), listedFor(feedback.Shows(events, live.SessionID))
	done, limit := len(used), cfg.Feedback.MaxRetirements
	if done >= limit && !slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(used, (retirePlan{}).slot(id, listed)) }) {
		return "", capRefusal(limit, done, ids, owner)
	}
	plan := d.classify(read, ids, owner)
	if len(plan.listed) > 0 {
		d.tw.Emit(telemetry.Retire{Action: "sources", IDs: len(plan.listed)})
		return sourcesText(plan), nil
	}
	slots := map[string]string{}
	var fresh []string
	for _, id := range plan.acted() {
		slots[id] = plan.slot(id, listed)
		if !slices.Contains(used, slots[id]) && !slices.Contains(fresh, slots[id]) {
			fresh = append(fresh, slots[id])
		}
	}
	if done+len(fresh) > limit {
		return "", capRefusal(limit, done, plan.acted(), owner)
	}
	if verdict == "outdated" {
		plan.updated = map[string]string{}
		for _, id := range plan.retire {
			if f, ok := stored[id]; ok {
				plan.updated[id] = f.kind
			}
		}
	}
	// The history moves into the correction: the server deletes the
	// observations drawn from a retired fact, and their history with them.
	// The old text goes through the secret scan of every stored text,
	// whole (before the clause cuts it), and so does the completed note:
	// checkNote saw the agent's part only. A memory holding a secret is
	// the user's to delete, never copied into a correction.
	text := correction
	for _, id := range ids {
		m, err := read(id)
		if err != nil {
			continue
		}
		if err := secretRefusal(storedText{name: "the text of memory " + id, text: m.Text,
			advice: "A correction keeps the text it replaces, so rewriting the correction changes nothing. If it is a secret, the user can delete that memory with `backsight forget " + id +
				" --purge`; if it is not one, the user can retire it with `backsight forget " + id + "`. Then store the right fact with memory_store"}); err != nil {
			return "", err
		}
		text += beforeClause(m)
	}
	// The old text is added on the correction's last line, so the lines
	// are still the correction's.
	if err := secretRefusal(storedText{name: "the correction, completed with the text it replaces,", text: text, given: a.Correction,
		advice: "Each passes alone. Reword the end of the correction, which the old text follows, and call memory_credit again; " +
			"if that changes nothing, the old text is the cause and the user can retire what it replaces with `backsight forget " + strings.Join(ids, "`, `backsight forget ") + "`"}); err != nil {
		return "", err
	}
	sec, _ := key.get()
	res, err := storeNote(ctx, d.dirs, d.home, cfg, sec, d.generation, live.SessionID, live.Cwd, "correction", proj, text, noteOptions{Replaces: ids, Evidence: evidence, checked: true, byDefault: len(projects) != 1, projectArg: mcpProjectArg})
	d.tw.Emit(storeEvent("correction", res, true, err))
	if err != nil {
		return "", err
	}
	return d.retire(ctx, key, live, verdict, res.Document, invalidationReason(verdict, evidence, correction, res.Document), ids, plan, slots, owner)
}

// readID is the memory id memory_read's ref names: the id of a memory
// shown in this session that the ref starts with (8 characters or more),
// else the ref itself (a full id needs no show).
func (d mcpDeps) readID(ref string) (string, error) {
	live, found := d.live()
	if !paired(found) || fullUUIDRE.MatchString(ref) {
		return ref, nil
	}
	id, err := feedback.Resolve(ref, shownInSession(d.dirs, live.SessionID))
	switch {
	case errors.Is(err, feedback.ErrAmbiguous):
		return "", errors.New(ref + ": " + err.Error() + ": give more of its id")
	case err != nil:
		return ref, nil
	}
	return id, nil
}

// fullUUIDRE: a whole id, which needs no lookup among the shows.
var fullUUIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// memoryIDRE: what Hindsight ids look like (UUIDs); nothing that could
// turn into another path.
var memoryIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func scopesOK(r recall.Result) bool {
	for _, m := range r.Scopes {
		if m.OK {
			return true
		}
	}
	return len(r.Scopes) == 0
}

func scopeErrors(r recall.Result) string {
	var errs []string
	for name, m := range r.Scopes {
		if !m.OK {
			errs = append(errs, name+": "+m.Err)
		}
	}
	return strings.Join(errs, "; ")
}

// unknownProjectsNote: the line naming the projects asked for that the
// entity index does not know, with the closest names; empty when all are
// known, or when the index lists no projects (missing or older index): it
// cannot tell then. The search itself ran with every name.
func unknownProjectsNote(d paths.Dirs, projects []string) string {
	if len(projects) == 0 {
		return ""
	}
	idx, err := recall.LoadIndex(d.EntitiesFile())
	if err != nil {
		return ""
	}
	var unknown, closest []string
	for _, p := range projects {
		has, ok := idx.Has(p)
		if !ok {
			return ""
		}
		if !has && !slices.Contains(unknown, p) {
			unknown = append(unknown, safeProject(p))
			for _, c := range idx.Closest(p, 3) {
				if !slices.Contains(closest, c) {
					closest = append(closest, safeProject(c))
				}
			}
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	return instructions.UnknownProjects(unknown, closest[:min(len(closest), 3)])
}

// searchAnswer is memory_search's answer: past searchWholeRanks a hit is
// shortened, and the memories the call's context holds whole (shown,
// shownWhole) come back as their id only. It ends with end, after a blank
// line ("": none).
func searchAnswer(r recall.Result, shown map[string]bool, end string) string {
	if len(r.Hits) == 0 {
		return "nothing in memory\n"
	}
	text := searchTextIn(r, searchLayout{compact: true, shown: shown})
	if end != "" {
		text += "\n" + end + "\n"
	}
	return text
}

// shownWhole is the memories the context of this call already holds whole,
// which its search answer gives as their id only: those in the session's
// seen set (the main agent's, back to what a compaction replayed) that one
// of the main agent's shows gave whole (not a search line past
// searchWholeRanks). None unless the call is certainly the session's own
// (ownSession) and no subagent of it is running (its calls reach this
// server too, and the server cannot tell them apart); none when the
// journal or the state cannot be read: every hit is then whole. journal
// reads the session's journal.
func (d mcpDeps) shownWhole(live session.Live, found string, journal func() ([]feedback.Event, error)) map[string]bool {
	if !ownSession(found) || !session.ValidID(live.SessionID) {
		return nil
	}
	st, err := session.Store{Dir: d.dirs.SessionsDir()}.Load(live.SessionID)
	if err != nil || len(st.Seen) == 0 || subagentsRunning(st, now()) {
		return nil
	}
	events, err := journal()
	if err != nil {
		return nil
	}
	whole := map[string]bool{}
	for _, s := range feedback.Shows(events, live.SessionID) {
		if s.Agent == "" && (s.Path != "search" || s.Rank <= searchWholeRanks) {
			whole[s.ID] = true
		}
	}
	shown := map[string]bool{}
	for _, id := range st.Seen {
		if whole[id] {
			shown[id] = true
		}
	}
	return shown
}

// storeSimilarHeader opens the similar memory of a memory_store answer,
// storeSimilarsHeader its similar memories (a correction's): the
// PostToolUse hook journals the memories below it as shown (storeShows).
const (
	storeSimilarHeader  = "Similar memory: does this fact update or repeat it?"
	storeSimilarsHeader = "Similar memories: does this fact update or repeat one of them?"
	storeSimilarChars   = 200 // of a similar memory's text, ellipsis included
	storeCorrectionHits = 2   // the similar memories a correction shows
)

// storeReply is memory_store's answer (SPEC §7, 0083 C4): the stored line,
// err when the note was kept but not sent, then the line to print. The
// best limit of hits at bar or above (the score after boost), if any, come
// before it, best first, on two lines each, its project then its text cut
// at 200 characters. With credit (memory_credit is offered), the answer
// says how to retire the memory the fact replaces, with memory_credit
// outdated, whose answer is the Updated line: this one offers none, since
// it retires nothing (decision 0096 §5). Without, an Updated line naming
// each joins the Saved one, a label as before (issue 317).
func storeReply(res storeResult, err error, hits []recall.Hit, bar float64, limit int, credit bool) string {
	var b strings.Builder
	b.WriteString(storeText(res))
	if err != nil {
		fmt.Fprintf(&b, "%s\n", err)
	}
	project := safeProject(res.Project)
	saved := instructions.SavedLine(project, res.Kind)
	var shown []recall.Hit
	for _, h := range hits {
		if h.Score >= bar {
			shown = append(shown, h)
		}
	}
	slices.SortStableFunc(shown, func(x, y recall.Hit) int { return cmp.Compare(y.Score, x.Score) })
	shown = shown[:min(len(shown), max(limit, 1))]
	if len(shown) == 0 {
		b.WriteString("Print this line in your final message:\n" + saved + "\n")
		return b.String()
	}
	header, hint, ask := storeSimilarHeader, instructions.StoreReplacesIt, "Print one line in your final message, Updated if the fact updates that memory:\n"
	if len(shown) > 1 {
		header, hint, ask = storeSimilarsHeader, instructions.StoreReplacesOne, "Print one line in your final message, an Updated line if the fact updates one of them:\n"
	}
	b.WriteString(header + "\n")
	for _, h := range shown {
		tail := h.ID // its date first when it has one (decision 0096 §7)
		if date := h.DateLabel(); date != "" {
			tail = date + ", " + h.ID
		}
		fmt.Fprintf(&b, "[%s]\n- %s (%s)\n", tagProject(h.Project), clip(singleLine(h.Text), storeSimilarChars), tail)
	}
	if credit {
		b.WriteString(hint + "\nOtherwise print this line in your final message (a repeat: say so in it):\n" + saved + "\n")
		return b.String()
	}
	b.WriteString(ask)
	for _, h := range shown {
		b.WriteString(instructions.UpdatedLine(project, res.Kind, h.ID) + "\n")
	}
	b.WriteString(saved + "\n")
	return b.String()
}

// newMCPDeps is the memory server of harness adapter, whose environment
// getenv names the session it was started for: its telemetry names the
// harness too.
func newMCPDeps(adapter harness.Adapter, getenv func(string) string, d paths.Dirs, home string, cfg config.Config, sec config.Secrets, eng *recall.Engine, generation int) mcpDeps {
	current := currentProject(home, cfg)
	tw := telemetry.New(d.State, telemetry.Common{V: instructions.Version, Project: current, BinaryVersion: buildinfo.Version, Client: adapter.ID()})
	return mcpDeps{dirs: d, home: home, cfg: cfg, sec: sec, engine: eng, current: current, tw: tw, generation: generation,
		sessionID: adapter.MCPCallSession(nil, nil, getenv), adapter: adapter, getenv: getenv}
}

// mcpTransport is the memory server's transport: stdio (tests replace it).
var mcpTransport = func() mcp.Transport { return &mcp.StdioTransport{} }

// newMCPCmd is `backsight mcp [--harness <id>] [--read-only]`. The harness whose
// integration starts the server names itself with --harness, as its hooks
// do (`backsight hook --harness <id>`); Claude Code's plugin names none,
// which is Claude Code's. The adapter then names each call's session
// (harness.Hooks.MCPCallSession).
func newMCPCmd() *cobra.Command {
	var harnessID string
	var readOnly bool
	cmd := setLook(&cobra.Command{
		Use:    "mcp",
		Short:  "Serve the memory tools to Claude Code over stdio (started by the plugin)",
		Args:   usageArgs(cobra.NoArgs),
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			adapter, ok := harness.ByID(harnessID)
			if !ok {
				return &output.Error{Code: output.Usage, Message: "--harness: no coding tool " + strconv.Quote(harnessID)}
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			generation := sendsGeneration(d) // before the config it goes with
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			eng, err := newEngine(cfg, sec)
			if err != nil {
				return err
			}
			ppid := os.Getppid()
			pstart, _ := session.ProcessStart(ppid)
			deps := newMCPDeps(adapter, os.Getenv, d, home, cfg, sec, eng, generation)
			deps.parentPID, deps.parentStart = ppid, pstart
			if readOnly {
				deps.readOnly, deps.tw = true, telemetry.Discard()
			}
			s := newMCPServer(deps)
			// Claude Code ends a session by closing stdin: a clean exit.
			if err := s.Run(cmd.Context(), mcpTransport()); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			return nil
		},
	}, lookPlain)
	cmd.Flags().StringVar(&harnessID, "harness", harness.ClaudeCode, "the coding tool that started this server")
	cmd.Flags().BoolVar(&readOnly, "read-only", false, "memory_search and memory_read only, writing nothing: for a program's agents")
	_ = cmd.Flags().MarkHidden("harness")
	return cmd
}
