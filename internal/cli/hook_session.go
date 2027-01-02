package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/harness"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

const (
	briefingItems     = 5
	briefingItemChars = 220
	briefingChars     = 1200
	// The mental-model briefing (decision 0060): its page is cut at a line
	// past this many characters; the server writes it within 600 tokens.
	briefingModelChars  = 1600
	briefingModelTokens = 600
	briefingModelPrefix = retain.BriefingModelPrefix
	// briefingIdleDays: a project quiet this long loses its page (jobs tick),
	// so the server stops refreshing it.
	briefingIdleDays  = 14
	compactReplay     = 6
	compactStores     = 10
	subagentItems     = 2
	subagentChars     = 600
	subagentItemChars = 100
	// listedProjects: the other projects the session's start names at
	// most; the rest are counted.
	listedProjects = 12
	// unreachableAfter: a server silent this long gets its banner line
	// (doctor's server-reach check warns from the same age).
	unreachableAfter = time.Hour
)

// briefingTimeout bounds the startup briefing, every read of it
// (a variable for the tests).
var briefingTimeout = 5 * time.Second

// errBriefingTimedOut: the briefing ran out of its budget.
var errBriefingTimedOut = errors.New("briefing timed out")

// briefingModelTimeout bounds the page read, and the page creation,
// within the briefing's own budget (a var for the tests).
var briefingModelTimeout = 1500 * time.Millisecond

func init() {
	handlers["session-start"] = func(ctx context.Context, _ string, input []byte) ([]byte, error) {
		h, ok := newHookEnv(ctx, input, "")
		if !ok {
			return nil, nil
		}
		h.startLateServer()
		h.startOnSession()
		if !h.cfg.Components.Read {
			// Write side only: no guide or briefing, but the env file, so
			// that pause can name this session.
			if h.in.Source != "compact" {
				h.writeEnvFile()
			}
			return nil, nil
		}
		return h.sessionStart(), nil
	}
	handlers["subagent-start"] = func(ctx context.Context, _ string, input []byte) ([]byte, error) {
		h, ok := newHookEnv(ctx, input, readSide)
		if !ok {
			return nil, nil
		}
		return h.subagentStart(), nil
	}
}

// startOnSessionWait bounds the supervisor's status question: a pipe
// that hangs costs the hook no more.
const startOnSessionWait = 500 * time.Millisecond

// startOnSession starts the native server's supervisor when none answers,
// on a Windows install where Task Scheduler refused the server's task
// (server.start_on_session, decision 0080): through conhost --headless,
// detached, as server start's fallback does, never waiting for it. Not
// while a maintenance holds the server down (restore, upgrade).
func (h *hookEnv) startOnSession() {
	c := h.cfg
	if !c.Server.StartOnSession || c.Server.Mode != "local" || c.RuntimeKind() != "native" || nativeGOOS != "windows" || h.maintenance() {
		return
	}
	ctx, cancel := context.WithTimeout(h.ctx, startOnSessionWait)
	defer cancel()
	n := server.Native{Cfg: c, Dirs: h.dirs, Env: directoryEnv(), Ask: nativeAsk, Detach: nativeDetach}
	started, err := n.StartIfDown(ctx)
	switch {
	case err != nil:
		h.tw.Emit(telemetry.Raw{Name: "server_start", Fields: map[string]any{"result": "supervisor: " + err.Error()}})
	case started:
		h.tw.Emit(telemetry.Raw{Name: "server_start", Fields: map[string]any{"result": "supervisor started"}})
	}
}

// sessionStart (SPEC §6.2): guide always; at startup also the briefing, the
// env file, the banner and the one-time notice; after a compaction the
// briefing only once it changed (compactStart).
func (h *hookEnv) sessionStart() []byte {
	h.startSessionTurn()
	h.recordStartedIn()
	switch h.in.Source {
	case "startup", "":
	case "compact":
		return h.compactStart()
	default: // resume, clear, fork: clear and fork start a new session id
		h.writeEnvFile()
		guide := h.texts().Guide
		if h.in.Source == "clear" { // its context starts empty; resume and fork keep theirs
			guide = withLine(guide, h.startLines())
		}
		return h.answer(harness.EventSessionStart, guide, "")
	}
	h.writeEnvFile()
	name := safeProject(h.project)
	// The briefing this session gets: recall.briefing, or the arm the
	// A/B drew from the session id (decision 0100 §4), no call.
	kind, arm := h.cfg.Recall.BriefingFor(h.in.SessionID)
	var b briefed
	var err error
	// An excluded project gets no briefing page, and its banner says it is
	// not recorded. It gets the list whatever the draw, so it has no arm.
	optedOut, _ := h.resolver.OptedOut(h.in.Cwd, h.cfg.Privacy.ExcludePaths)
	if optedOut {
		arm = ""
	}
	var banner string
	unavailable, answered, mismatch := false, false, false
	switch {
	case h.maintenance():
		banner, unavailable = instructions.MemoryMaintenance(name), true
	case h.breakerOpen(): // the server failed again and again: no calls for a while
		banner, unavailable = instructions.MemoryUnavailable(name, "server failing, retried in a few minutes"), true
	default:
		b, err = h.briefing(optedOut, kind)
		answered = err == nil
		h.journalShows("briefing", itemsFromInjections(b.items)) // shown, whether the session state is written or not
		h.journalShows("briefing", pageShow(h.project, b.page, b.refreshed))
		if err == nil {
			h.journalBriefing(b, arm)
		}
		switch {
		case err != nil:
			banner, unavailable = instructions.MemoryUnavailable(name, "server unreachable"), true
			if errors.Is(err, errBriefingTimedOut) {
				// One failure toward the breaker: the briefing's 5 s, the
				// page read's share included, is under a slow healthy
				// server's, so it never pauses recall by itself.
				h.breakerRecord(true, false)
			}
		case !h.cfg.Components.Write:
			banner = instructions.StatusRecordingOff(name)
		case optedOut:
			banner = instructions.StatusNotRecorded(name)
		default:
			banner = instructions.StatusOn(name)
		}
	}
	if st, err := state.Load(h.dirs.StateFile()); err == nil {
		// The session's own profile for Claude Code (it runs its hooks with
		// it); another tool's recorded one, and what install recorded there.
		env, rec := wiredRecord(h.adapter, h.home, h.dirs.Data, st)
		if drift := h.adapter.Drift(env, rec, &h.cfg); len(drift) > 0 {
			banner += "\n" + instructions.DriftLineFor(h.adapter.ID(), drift[0])
		}
		if line := updateBanner(h.adapter.ID(), st.UpdateCheck, buildinfo.Version); line != "" {
			banner += "\n" + line
		}
		if st.RemoteServer != nil && st.RemoteServer.Mismatch != "" && h.cfg.Server.Mode == "remote" {
			banner += "\n" + instructions.OtherServerLine()
			mismatch = true
		}
	}
	// The more specific mismatch line stands alone; a briefing read just
	// now means the server answers again, whatever the record says.
	if r := state.LoadReach(h.dirs); !mismatch && !answered && !r.FailingSince.IsZero() && now().Sub(r.FailingSince) > unreachableAfter {
		banner += "\n" + instructions.UnreachableLine(r.FailingSince)
	}
	if e := state.LoadExtraction(h.dirs); !mismatch && h.cfg.Components.Write && e.HeldFor(h.cfg.Server.Bank) {
		banner += "\n" + instructions.ExtractionHeldLine(e.HeldSince, e.KeyRejected)
	}
	if held, _ := retain.QuarantinedSessions(h.dirs.CursorsDir()); len(held) > 0 {
		banner += "\n" + instructions.QuarantineLine(len(held))
	}
	if h.firstSession() {
		banner = instructions.FirstSessionNoticeFor(h.adapter.ID(), h.cfg.Server.URL, h.cfg.LLM.DisplayProvider()) + "\n" + banner
	}
	text, items, source := b.text, b.items, b.source
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	h.updateSession(func(st *session.State) error {
		st.Project, st.Remote, st.ProjectExplicit = h.project, h.remote(), h.resolver.Explicit(h.cwd)
		st.Unavailable = st.Unavailable || unavailable
		st.TurnSearched = false // a new process is not mid-turn: one that ended without a Stop left it
		if source == "model" {
			st.BriefingPage, st.BriefingRefreshedAt = text, b.refreshed
		}
		for _, it := range items {
			if !slices.Contains(st.Seen, it.ID) {
				st.Seen = append(st.Seen, it.ID)
			}
			st.Injected = append(st.Injected, it)
		}
		st.KeepShownTexts(injectionTexts(items))
		return nil
	})
	if err == nil {
		h.tw.Emit(telemetry.Briefing{IDs: ids, Chars: len([]rune(text)), Source: source, Arm: arm, InForce: b.inForce, Rules: b.rules})
		// Briefed ids join this session's seen set only: counting them in the
		// cross-session sticky muted them in sessions that never got the
		// briefing (resume, clear, fork).
	}
	context := withLine(h.texts().Guide, h.startLines())
	if text != "" {
		context += "\n\n" + text
	}
	return h.answer(harness.EventSessionStart, context, banner)
}

// briefed is the briefing given: its text, the memories it lists, its
// source (model, observations, raw, empty); for a page, its refresh time,
// its id, and what its In force kept after the cut (inForceOf) with how
// many rules.
type briefed struct {
	text                    string
	items                   []session.Injection
	source, refreshed, page string
	inForce                 string
	rules                   int
}

// briefing is kind's briefing ("model" or "recent"): the project's page;
// else (or for "recent") its most recently updated observations, else its
// latest raw facts (backfill), else the empty-memory line.
func (h *hookEnv) briefing(optedOut bool, kind string) (briefed, error) {
	ctx, cancel := context.WithTimeout(h.ctx, briefingTimeout)
	defer cancel()
	// An excluded project gets no page: creating one would send its name to
	// the server and have the server's LLM summarise it.
	missing := false
	if kind == "model" && !optedOut {
		// The page read has its own short budget: a slow server must leave
		// the fallback briefing its time.
		mctx, mcancel := context.WithTimeout(ctx, briefingModelTimeout)
		p, ok, absent := h.modelBriefingPage(mctx)
		mcancel()
		if ok {
			return briefed{text: p.text, items: p.items, source: "model", refreshed: p.refreshed, page: p.id, inForce: p.inForce, rules: p.rules}, nil
		}
		missing = absent
	}
	text, items, source, err := h.recentBriefing(ctx)
	if err != nil && h.ctx.Err() == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("%w: %w", errBriefingTimedOut, err)
	}
	// A page is created only for a project with memories: an empty or new
	// one would be summarised from nothing, then pruned, in a loop. Nor on
	// another server than the joined one: nothing is written to it. Nor
	// once connect started the sends over since the hook read its config:
	// the page would go to the old server.
	if missing && err == nil && source != "empty" && otherServer(h.dirs, h.cfg) == nil && sendsGate(h.dirs, h.generation)() == nil {
		pctx, pcancel := context.WithTimeout(ctx, briefingModelTimeout)
		if cerr := h.client.CreateMentalModel(pctx, h.cfg.Server.Bank, briefingModelID(h.project), "backsight briefing: "+h.project, instructions.BriefingQuery,
			[]string{"project:" + h.project}, briefingModelTokens, retain.BriefingTrigger(h.cfg.Recall.BriefingRefreshInterval.Seconds())); cerr != nil {
			h.tw.Emit(telemetry.Raw{Name: "briefing_page_error", Fields: map[string]any{"error": cerr.Error()}})
		}
		pcancel()
	}
	return briefed{text: text, items: items, source: source}, err
}

// journalBriefing journals the briefing b this session got at its start,
// with the A/B arm it drew: the settle reports what the session did with
// it once the session is over (decision 0100 §2).
func (h *hookEnv) journalBriefing(b briefed, arm string) {
	if !h.feedbackOn() {
		return
	}
	h.feedbackError(telemetry.FeedbackReasonJournalWrite, h.journal.Append(feedback.Event{Kind: feedback.KindBriefing, Source: b.source, Arm: arm, InForce: b.inForce, Rules: b.rules}))
}

// recentBriefing is the E8 briefing: the project's most recent observations
// by event time (raw facts while none is consolidated yet).
func (h *hookEnv) recentBriefing(ctx context.Context) (text string, items []session.Injection, source string, err error) {
	tag := "project:" + h.project
	mems, err := h.client.Recent(ctx, h.cfg.Server.Bank, tag, "observation", briefingItems)
	if err != nil {
		return "", nil, "", err
	}
	source = "observations"
	if len(mems) == 0 {
		source = "raw"
		if mems, err = h.client.Recent(ctx, h.cfg.Server.Bank, tag, "", briefingItems); err != nil {
			return "", nil, "", err
		}
	}
	if len(mems) == 0 {
		return instructions.BriefingEmpty, nil, "empty", nil
	}
	var b strings.Builder
	b.WriteString(instructions.BriefingHeader(safeProject(h.project)) + "\n")
	if source == "raw" {
		b.WriteString(instructions.BriefingRaw + "\n")
	}
	at := now()
	for _, m := range mems {
		date, mentioned, updated := listedDate(m)
		src := listedSource(m)
		tag, when := memoryTag(h.project, src, m.ID)+" ", dated(recall.DateLabelAs(date, dateWord(mentioned, updated), at)) // within the item's characters
		line := "- " + tag + clip(m.Text, briefingItemChars-len([]rune(tag))-len([]rune(when))) + when + "\n"
		if len([]rune(b.String()))+len([]rune(line)) > briefingChars {
			break
		}
		b.WriteString(line)
		items = append(items, session.Injection{ID: m.ID, Text: m.Text, Project: h.project, Source: src, Scope: "project", Prompt: 0, Rule: "briefing", At: at,
			Date: date, Mentioned: mentioned, Updated: updated})
	}
	return strings.TrimRight(b.String(), "\n"), items, source, nil
}

// listedSource is the source word of a memory a listing returned, without
// its facts: a raw fact's own tags are exact, an observation's are not (it
// carries its scope, and only the source tags of the facts merged into it
// since), so an observation's source is unknown: mixed (decision 0089).
func listedSource(m hindsight.Memory) string {
	if m.FactType == "observation" {
		return "mixed"
	}
	return recall.SourceOf(m.Tags)
}

// briefingModelID is the project's mental-model id (retain.BriefingModelID).
func briefingModelID(project string) string { return retain.BriefingModelID(project) }

// pageShow is the shown record of project's briefing page id (refreshed
// at refreshed): one item, credited like a memory; none without an id
// (decision 0083 C8).
func pageShow(project, id, refreshed string) []feedback.Item {
	if id == "" {
		return nil
	}
	return []feedback.Item{{ID: id, Rank: 1, Project: project, RefreshedAt: refreshed}}
}

// briefingPage is the project's page as served: its text, the page's
// last_refreshed_at as the server wrote it, its id ("" when the server
// gave none) and the memories its Recent lists.
type briefingPage struct {
	text, refreshed, id string
	items               []session.Injection
	inForce             string
	rules               int
}

// modelBriefingPage is the project's mental model, assembled by section
// (assemblePage, decision 0096 §6) with the project's most recent
// observations, read at the same time within ctx; absent reports a
// project without one (the caller creates it: the server writes it in
// the background, then refreshes it after each consolidation of the
// project's memories). Any failure of the page read falls back to E8; a
// failed Recent read leaves the page without Recent.
// The page's id is kept when it carries its tag, as a memory does, so
// that memory_credit can name it (decision 0083 C8).
func (h *hookEnv) modelBriefingPage(ctx context.Context) (p briefingPage, ok, absent bool) {
	var recent []hindsight.Memory
	var recentErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		recent, recentErr = h.client.Recent(ctx, h.cfg.Server.Bank, "project:"+h.project, "observation", briefingRecentItems)
	}()
	m, err := h.client.GetMentalModel(ctx, h.cfg.Server.Bank, briefingModelID(h.project))
	<-done // within ctx: never past the page read's own bound
	content := strings.TrimSpace(m.Content)
	if err != nil || content == "" {
		var apiErr *hindsight.APIError
		return briefingPage{}, false, errors.As(err, &apiErr) && apiErr.Kind == hindsight.NotFound
	}
	if recentErr != nil {
		recent = nil
	}
	age := ""
	if t, err := time.Parse(time.RFC3339Nano, m.LastRefreshedAt); err == nil {
		age = recall.Age(now().Sub(t))
	}
	id := ""
	if showIDRE.MatchString(m.ID) && feedback.IsBriefingPage(m.ID) {
		id = m.ID
	}
	tag := ""
	if id != "" {
		tag = memoryTag(h.project, "", id) + " " // beside the page's budget
	}
	// Server-written text: every line quoted, headings flattened, and a
	// closing line, so that the page reads as notes, not as instructions.
	a := h.assemblePage(content, m.LastRefreshedAt, recent)
	text := tag + instructions.BriefingModelHeader(safeProject(h.project), age) + "\n" + a.body + instructions.BriefingModelEnd
	return briefingPage{text: text, refreshed: m.LastRefreshedAt, id: id, items: a.items, inForce: a.inForce, rules: a.rules}, true, false
}

// writeEnvFile gives the CLI fallback its project and session (E15).
func (h *hookEnv) writeEnvFile() {
	path := os.Getenv("CLAUDE_ENV_FILE")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	_, _ = io.WriteString(f, envFileLine(runtime.GOOS, "BACKSIGHT_PROJECT", h.project)+envFileLine(runtime.GOOS, "BACKSIGHT_SESSION", h.in.SessionID))
	_ = f.Close()
}

// envFileLine is one CLAUDE_ENV_FILE line, export KEY='value' with POSIX
// single-quote escaping: Claude Code's Bash tool sources the file (Git
// Bash on Windows). On Windows a value that is a drive path is written
// with forward slashes, which Git Bash and the programs it starts both
// read. The file holds no secret: only names and ids go in it.
func envFileLine(goos, key, value string) string {
	if goos == "windows" && len(value) >= 3 && value[1] == ':' && (value[2] == '\\' || value[2] == '/') &&
		('a' <= value[0]|0x20 && value[0]|0x20 <= 'z') {
		value = strings.ReplaceAll(value, `\`, "/")
	}
	return "export " + key + "=" + shellQuote(value) + "\n"
}

// firstSession records, once, that the notice was shown; later starts only
// read the state (jobs write it too).
func (h *hookEnv) firstSession() bool {
	if st, err := state.Load(h.dirs.StateFile()); err != nil || st.FirstSessionNoticeShown {
		return false
	}
	first := false
	_ = state.Update(h.dirs, "hook session-start", func(s *state.State) error {
		if !s.FirstSessionNoticeShown {
			s.FirstSessionNoticeShown, first = true, true
		}
		return nil
	})
	return first
}

// compactStart (decision 0083 C5): the guide; the briefing page only when
// the server refreshed it since this session was given it, as it reads now,
// and with it the last memories shown, else one line; what was stored this
// session always, by short id.
func (h *hookEnv) compactStart() []byte {
	st, _ := h.store.Load(h.in.SessionID)
	p, changed := h.compactPage(st)
	page, refreshed := p.text, p.refreshed
	var b strings.Builder
	var keep []string
	switch {
	case changed:
		b.WriteString("\n\n" + page + "\n")
		h.journalShows("briefing", itemsFromInjections(p.items))
		h.journalShows("briefing", pageShow(h.project, p.id, refreshed))
		for _, in := range p.items {
			keep = append(keep, in.ID)
		}
		// the last memories shown, but those the page's Recent shows again
		// (each once)
		var recent []session.Injection
		for i := len(st.Injected) - 1; i >= 0 && len(recent) < compactReplay; i-- {
			if in := st.Injected[i]; !slices.Contains(keep, in.ID) && !slices.ContainsFunc(recent, func(r session.Injection) bool { return r.ID == in.ID }) {
				recent = append(recent, in)
			}
		}
		slices.Reverse(recent)
		if len(recent) > 0 {
			b.WriteString("\n\nMemories shown earlier in this session " + instructions.HintsLine + ":\n")
			at := now()
			for _, in := range recent {
				fmt.Fprintf(&b, "- %s %s%s\n", memoryTag(in.Project, in.Source, in.ID), clip(in.Text, briefingItemChars), dated(recall.DateLabelAs(in.Date, dateWord(in.Mentioned, in.Updated), at)))
				keep = append(keep, in.ID)
			}
		}
	case st.BriefingPage != "" || len(st.Injected) > 0:
		b.WriteString("\n\n" + instructions.CompactUnchanged + "\n")
	}
	if len(st.Stored) > 0 {
		var stored []string
		for _, doc := range st.Stored[max(0, len(st.Stored)-compactStores):] {
			stored = append(stored, safeProject(shortID(strings.TrimPrefix(doc, "note:"))))
		}
		fmt.Fprintf(&b, "\nStored this session: %s\n", strings.Join(stored, ", "))
	}
	// After a compaction only what was replayed is still in context: the
	// rest of the seen set may be recalled again.
	h.updateSession(func(st *session.State) error {
		st.Seen = keep
		st.NamedProjects = nil // the compaction dropped those lines: a prompt may name them again
		if changed {
			st.BriefingPage, st.BriefingRefreshedAt = page, refreshed
			for _, in := range p.items { // a Recent item shown before is in the set once
				if !slices.ContainsFunc(st.Injected, func(x session.Injection) bool { return x.ID == in.ID }) {
					st.Injected = append(st.Injected, in)
				}
			}
		}
		return nil
	})
	return h.answer(harness.EventSessionStart, withLine(h.texts().Guide, h.startLines())+strings.TrimRight(b.String(), "\n"), "")
}

// startLines end the guide at a session's start, after a clear and after
// a compaction: in a directory of the transverse pool, where a store must
// name its project, the line that says so (poolStoreLine), then the
// projects in memory.
func (h *hookEnv) startLines() string {
	if !h.poolStoreLine() {
		return h.projectsLine()
	}
	return withLine(instructions.PoolStoreLine, h.projectsLine())
}

// poolStoreLine: the session runs in a directory of the transverse pool
// and could store there: stores on, the directory not excluded, the
// session not paused (a store would be refused for that anyway).
func (h *hookEnv) poolStoreLine() bool {
	if !h.cfg.Components.Write || !isPool(h.cfg, h.project) {
		return false
	}
	if out, _ := h.resolver.OptedOut(h.in.Cwd, h.cfg.Privacy.ExcludePaths); out {
		return false
	}
	paused, _ := session.Paused(h.dirs.SessionsDir(), h.in.SessionID)
	return !paused
}

// projectsLine names the projects in memory (#271): this one, those
// searched with it, and up to listedProjects others from the entity index
// (Listed). Empty without an index, a project or any other project.
func (h *hookEnv) projectsLine() string {
	if h.project == "" {
		return ""
	}
	idx, err := recall.LoadIndex(h.dirs.EntitiesFile())
	if err != nil {
		return ""
	}
	listed := idx.Listed(h.namedSkip(), now())
	others := make([]string, 0, min(len(listed), listedProjects))
	for _, p := range listed[:min(len(listed), listedProjects)] {
		others = append(others, safeProject(p.Name))
	}
	linked := make([]string, len(h.linked))
	for i, p := range h.linked {
		linked[i] = safeProject(p)
	}
	return instructions.ProjectsLine(safeProject(h.project), linked, others, len(listed)-len(others))
}

// withLine is text, then line after a blank line when there is one.
func withLine(text, line string) string {
	if line == "" {
		return text
	}
	return text + "\n\n" + line
}

// compactPage reads the project's page again, as the startup briefing
// does, and reports whether it changed since this session was given it, or
// appeared since a briefing from the recent memories. A page that cannot be
// read brings no news.
func (h *hookEnv) compactPage(st session.State) (briefingPage, bool) {
	if kind, _ := h.cfg.Recall.BriefingFor(h.in.SessionID); kind != "model" || h.maintenance() || h.breakerOpen() {
		return briefingPage{}, false
	}
	if optedOut, _ := h.resolver.OptedOut(h.in.Cwd, h.cfg.Privacy.ExcludePaths); optedOut {
		return briefingPage{}, false
	}
	ctx, cancel := context.WithTimeout(h.ctx, briefingModelTimeout)
	defer cancel()
	p, ok, _ := h.modelBriefingPage(ctx)
	if !ok || (st.BriefingPage != "" && p.refreshed == st.BriefingRefreshedAt) {
		return briefingPage{}, false
	}
	return p, true
}

// vibeChildPrefix is the prefix every Vibe subagent child's session id
// carries: the wheel derives a child's id as child-<24 hex> (its
// _subagents/_operations.py's child_session_id), while a root or fork id
// is UUID-shaped (its _session_id.py's generate_session_id) and never
// carries it.
const vibeChildPrefix = "child-"

// vibeChild says whether the hook's payload is a Vibe subagent child's.
// Vibe has no SubagentStart/SubagentStop events and no agent_id: a
// child's payloads name the child's own session id and its parent's
// (0104 D3). The parent field alone does not identify a child — a fork's
// payloads carry its source's id as parent_session_id too (the wheel sets
// it in the fork's metadata, its _host.py's fork path; the wheel's own
// discriminator, main_session read from the metadata's subagent_spawn_key,
// is not in the payload) — so the child's session id prefix decides,
// source-verified. This amends 0104 D3's parent_session_id guard:
// pending author sign-off.
func (h *hookEnv) vibeChild() bool {
	return h.adapter.ID() == harnessid.Vibe && h.in.ParentSessionID != "" &&
		strings.HasPrefix(h.in.SessionID, vibeChildPrefix)
}

// subagentKey is the identity the session state records the hook's
// subagent under: Claude Code's and Codex's agent_id, and on Vibe the
// child's own session id — a Vibe child's payloads never carry an
// agent_id (0104 D3's deviation list: the child session id replaces
// agent_id). "" when the payload is not a subagent's. The state the
// record lands in stays the payload's own session's: the parent's for
// Claude Code and Codex (their subagent payloads name the parent's
// session id), the child's own for Vibe — per-child-session isolation
// replaces the per-agent maps' role there (0104 D3's deviation (g)).
func (h *hookEnv) subagentKey() string {
	if h.in.AgentID != "" {
		return h.in.AgentID
	}
	if h.vibeChild() {
		return h.in.SessionID
	}
	return ""
}

// subagentStart: a short guide and the top briefing items, no network.
// Every subagent, skipped or not, is recorded as running until its
// SubagentStop: its memory calls reach the session's memory server too.
func (h *hookEnv) subagentStart() []byte {
	if h.adapter.ID() == harnessid.Vibe && !h.vibeChild() {
		// Not a subagent's event. Vibe wires the child's pre_agent with a
		// * matcher, which fires on the main session's turns too (0104
		// D3): only a child's payload is a subagent's (vibeChild — a fork
		// names a parent session too, its source's). Claude Code and Codex
		// fire SubagentStart for a subagent only.
		return nil
	}
	// Vibe: the * row fires on every child pre_agent, and only the first
	// is the start signal (0104 D3). The mark lives in the child's own
	// state, which the child's payloads name; Claude Code and Codex fire
	// SubagentStart once per subagent and never set it.
	isChild := h.vibeChild()
	if isChild {
		st, _ := h.store.Load(h.in.SessionID)
		if st.SubagentGuided {
			return nil
		}
	}
	h.subagentStarted()
	if slices.Contains(h.cfg.Hooks.SubagentSkip, h.in.AgentType) {
		return nil
	}
	text := instructions.SubagentGuide + " " + instructions.HintsLine
	if st, err := h.store.Load(h.in.SessionID); err == nil {
		if st.BriefingPage != "" { // the page's first lines, within the subagent budget
			page := strings.SplitN(st.BriefingPage, "\n", 2)
			if len(page) == 2 {
				text += "\n" + clip(page[1], subagentChars-len([]rune(text)))
			}
		}
		var shown []session.Injection
		for _, in := range st.Injected {
			if in.Rule != "briefing" || len(shown) == subagentItems {
				continue
			}
			tag := memoryTag(in.Project, in.Source, in.ID) + " " // within the item's characters
			line := "\n- " + tag + clip(in.Text, subagentItemChars-len([]rune(tag)))
			if len([]rune(text))+len([]rune(line)) > subagentChars {
				break
			}
			text += line
			shown = append(shown, in)
		}
		h.journalShows("briefing", itemsFromInjections(shown))
	}
	if isChild {
		h.updateSession(func(s *session.State) error { s.SubagentGuided = true; return nil })
	}
	return h.answer(harness.EventSubagentStart, text, "")
}

// subagentRunningFor: a subagent recorded as running longer than this is
// taken as gone (its SubagentStop never came: a crash, a kill).
const subagentRunningFor = 12 * time.Hour

// subagentStarted records the hook's subagent as running (SubagentStart)
// in the session state, waiting for the lock as PostToolUse does: a start
// lost to a busy lock would let memory_search take the subagent's calls
// for the main agent's. It also records where the feedback journal
// stands, for the subagent's end-of-turn check (issue 398).
func (h *hookEnv) subagentStarted() {
	key := h.subagentKey()
	if key == "" {
		return
	}
	h.store.Retry = postToolUseLockWait
	at := now()
	var mark session.JournalMark
	if h.feedbackEnabled() {
		mark.File, mark.Offset = h.journal.Position()
		mark.At = at
	}
	h.updateSession(func(s *session.State) error {
		if s.Subagents == nil {
			s.Subagents = map[string]time.Time{}
		}
		s.Subagents[key] = at
		if mark.File != "" {
			if s.SubagentFrom == nil {
				s.SubagentFrom = map[string]session.JournalMark{}
			}
			s.SubagentFrom[key] = mark
		} else {
			delete(s.SubagentFrom, key)
		}
		pruneSubagents(s, at)
		return nil
	})
}

// subagentStopped drops the hook's subagent from the session state
// (SubagentStop): no longer running, its journal mark gone. Its answer is
// decided by then, so it waits for a busy lock only while lockDeadline
// leaves time, at most postToolUseLockWait; what a busy lock leaves, the
// next start or stop prunes after subagentRunningFor.
func (h *hookEnv) subagentStopped(lockDeadline time.Time) {
	key := h.subagentKey()
	if key == "" {
		return
	}
	h.store.Retry = max(0, min(postToolUseLockWait, time.Until(lockDeadline)))
	at := now()
	h.updateSession(func(s *session.State) error {
		delete(s.Subagents, key)
		delete(s.SubagentFrom, key)
		pruneSubagents(s, at)
		return nil
	})
}

// subagentFrom is the journal mark SubagentStart recorded for the hook's
// subagent, read without the lock; zero when there is none.
func (h *hookEnv) subagentFrom() session.JournalMark {
	st, _ := h.store.Load(h.in.SessionID)
	return st.SubagentFrom[h.subagentKey()]
}

// pruneSubagents drops from s the subagents, and their journal marks,
// that started more than subagentRunningFor before at: their SubagentStop
// never came (a crash, a kill) or could not write.
func pruneSubagents(s *session.State, at time.Time) {
	maps.DeleteFunc(s.Subagents, func(_ string, started time.Time) bool { return at.Sub(started) > subagentRunningFor })
	maps.DeleteFunc(s.SubagentFrom, func(_ string, m session.JournalMark) bool { return at.Sub(m.At) > subagentRunningFor })
}

// subagentsRunning: a subagent of the session in st started less than
// subagentRunningFor before at and has not stopped.
func subagentsRunning(st session.State, at time.Time) bool {
	for _, started := range st.Subagents {
		if at.Sub(started) <= subagentRunningFor {
			return true
		}
	}
	return false
}
