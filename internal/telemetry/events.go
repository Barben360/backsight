package telemetry

import "encoding/json"

// ScopeResult is one recall scope inside a prompt event.
type ScopeResult struct {
	OK  bool `json:"ok"`
	MS  int  `json:"ms"`
	Raw int  `json:"raw"`
}

// Prompt is the UserPromptSubmit decision and what it injected.
type Prompt struct {
	N        int                    `json:"n"`
	Decision string                 `json:"decision"` // recall | skip
	Reason   string                 `json:"reason,omitempty"`
	Plen     int                    `json:"plen"`
	Lang     string                 `json:"lang,omitempty"` // fr | en (decision 0058)
	Scopes   map[string]ScopeResult `json:"scopes,omitempty"`
	Above    int                    `json:"above"`
	Injected int                    `json:"injected"`
	IDs      []string               `json:"ids"`
	Top      float64                `json:"top"`
	MS       int                    `json:"ms"`
	Nudged   bool                   `json:"nudged"`
	Hinted   bool                   `json:"hinted"`
	Detector *string                `json:"detector"` // rule | approval | null
	Chars    int                    `json:"chars"`
	// Empty: why a recall decision injected nothing (error | no_candidates |
	// below_floor | all_seen | capped); unset when it injected something.
	Empty string `json:"empty,omitempty"`
	// What the per-prompt limits left out (issue 328): memories above the
	// floor cut by recall.prompt_hits (CutCount) or because they no longer
	// fit recall.prompt_chars (CutSize), and memories shown as a shortened
	// headline (Shortened).
	CutCount  int `json:"cut_count,omitempty"`
	CutSize   int `json:"cut_size,omitempty"`
	Shortened int `json:"shortened,omitempty"`
	// What the ranking rules did to the recall (decision 0096 §3): the
	// hits the date tie-break moved among those the search returned
	// (Moved, recall.date_tiebreak) and the hits left out for their kind
	// (Skipped, recall.prompt_skip_kinds).
	Moved   int `json:"moved,omitempty"`
	Skipped int `json:"skipped,omitempty"`
	// What the reranker floors cut (issue 401): the best score among the
	// candidates they cut (BestBelow) and how many of those scored at
	// least NearFloorFrom (NearFloor); absent when nothing was cut.
	BestBelow float64 `json:"best_below,omitempty"`
	NearFloor int     `json:"near_floor,omitempty"`
}

// NearFloorFrom is the lower end of the band under the floor that the
// prompt event counts (Prompt.NearFloor): the candidates in
// [NearFloorFrom, floor).
const NearFloorFrom = 0.3

// Store is one backsight store or memory_store call: saved, updated (the
// note replaces memories) or refused. Kind is the note kind, empty when
// the call was refused before it was parsed. Reason is why a refused call
// was refused, one of StoreReasons; empty on a saved or updated one.
type Store struct {
	Result string `json:"result"` // saved | updated | refused
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
	// SecretKinds is, for the reason secret only, the kinds of the rules
	// that found something (redact.Kinds, a set compiled in), sorted.
	SecretKinds []string `json:"secret_kinds,omitempty"`
}

// The reasons a store was refused, one per refusal path. A closed set: the
// event never carries an error text.
const (
	StoreReasonKind      = "kind"       // not a note kind
	StoreReasonEmpty     = "empty"      // no text
	StoreReasonWriteOff  = "write_off"  // components.write is off
	StoreReasonProject   = "project"    // the project argument is not a valid name
	StoreReasonNoProject = "no_project" // a session in the transverse pool named no project
	StoreReasonSecret    = "secret"     // the text holds a secret
	StoreReasonPaused    = "paused"     // the session is paused
	StoreReasonExcluded  = "excluded"   // the directory, or one of the turn's, is excluded
	StoreReasonNoSession = "no_session" // the call names no session (Codex)
	StoreReasonPauseOpen = "pause_open" // a session is paused and the server cannot tell which is the call's
	StoreReasonOutbox    = "outbox"     // the note could not be queued
	StoreReasonServer    = "server"     // the server refused the note: quarantined
	StoreReasonOther     = "other"      // any other refusal
)

// StoreReasons is every StoreReason* value.
var StoreReasons = []string{StoreReasonKind, StoreReasonEmpty, StoreReasonWriteOff, StoreReasonProject, StoreReasonNoProject,
	StoreReasonSecret, StoreReasonPaused, StoreReasonExcluded, StoreReasonNoSession, StoreReasonPauseOpen, StoreReasonOutbox,
	StoreReasonServer, StoreReasonOther}

func (Store) EventName() string { return "store" }

// Outcome is what followed the previous prompt's injection.
type Outcome struct {
	N            int      `json:"n"`
	IDs          []string `json:"ids"`
	Searched     bool     `json:"searched"`
	Credited     *string  `json:"credited"` // exact | free | empty | null
	Contradicted bool     `json:"contradicted"`
	// CreditSource: tool (a memory_credit call of the main agent in the
	// turn), else citation (a credit found in the reply), else empty.
	CreditSource string `json:"credit_source,omitempty"`
}

// Reply is how a finished reply used memory (Stop): the per-turn search
// and credit rates of C12.
type Reply struct {
	N        int    `json:"n"`
	Credit   string `json:"credit"` // exact | free | empty | "" (silent)
	Searched bool   `json:"searched"`
}

// Briefing is SessionStart's briefing. Arm: the A/B arm the session drew
// (recall.briefing_ab, decision 0100 §4), absent with it off; InForce
// and Rules: for a page, whether its In force survived the size cut
// (kept | cut | dropped | none) and how many rules it kept (0100 §3).
type Briefing struct {
	IDs     []string `json:"ids"`
	Chars   int      `json:"chars"`
	Source  string   `json:"source"` // model | observations | raw | empty
	Arm     string   `json:"arm,omitempty"`
	InForce string   `json:"in_force,omitempty"`
	Rules   int      `json:"rules,omitempty"`
}

// BriefingOutcome is what a session did with its briefing over the whole
// session, emitted by jobs tick's settle once the session is over
// (decision 0100 §3; feedback.BriefingOutcome says each field).
type BriefingOutcome struct {
	UsedIDs       []string `json:"used_ids"`
	Source        string   `json:"source,omitempty"`
	Arm           string   `json:"arm,omitempty"`
	Page          bool     `json:"page"`
	PageCredited  bool     `json:"page_credited"`
	PageTurn      int      `json:"page_turn,omitempty"`
	Items         int      `json:"items"`
	Turns         int      `json:"turns"`
	Used          int      `json:"used"`
	FirstSearched bool     `json:"first_searched"`
	InForce       string   `json:"in_force,omitempty"`
	Rules         int      `json:"rules,omitempty"`
}

// Tool is one MCP tool call. QueriesN and QueryHits (memory_search):
// how many queries it asked and, in their order, each one's count of the
// hits returned (decision 0083 C8). ResultChars: the characters of the
// answer, its weight in Claude's context.
type Tool struct {
	Name        string `json:"name"`
	MS          int    `json:"ms"`
	Hits        int    `json:"hits"`
	OK          bool   `json:"ok"`
	Live        string `json:"live,omitempty"` // MCP: record | session | stale | none, or call | unrecorded | none under a harness naming each call's session (how the server found its session: by its parent pid, by the session id, by the call's own with or without its hook record)
	QueriesN    int    `json:"queries_n,omitempty"`
	QueryHits   []int  `json:"query_hits,omitempty"`
	ResultChars int    `json:"result_chars,omitempty"`
}

// Credit is one memory_credit call: its verdict, how many ids it named
// and whether it was accepted.
type Credit struct {
	Verdict string `json:"verdict"` // used | confirmed | none | wrong | outdated | invalid
	IDs     int    `json:"ids_n"`
	OK      bool   `json:"ok"`
}

// Retire is what a wrong or outdated verdict did: retired (raw facts
// invalidated), partly (some, before the server refused one), hidden
// (observations hidden on this machine) or sources (observations whose
// facts were listed first), with how many memories. A verdict that both
// invalidated and hid emits one event of each. Never an id or a text.
type Retire struct {
	Action string `json:"action"` // retired | partly | hidden | sources
	IDs    int    `json:"ids_n"`
}

// CreditCheck is the end-of-turn check of one agent's turn that showed
// memories: declared, blocked, undeclared or check_skipped, with the
// honesty flags of its declaration. AfterBlock: a declared or undeclared
// turn that an earlier check of the turn blocked.
type CreditCheck struct {
	Outcome    string   `json:"outcome"`
	Shown      int      `json:"shown"`
	Flags      []string `json:"flags,omitempty"`
	AfterBlock bool     `json:"after_block,omitempty"`
}

// StopBlock is what one end-of-turn block produced, emitted when the
// blocked turn ends again (decision 0083 C8): what the agent declared
// then (used, confirmed, corrected for wrong or outdated, none) or refused
// (no declaration), the paths of the memories shown when it blocked, how
// many memories it listed, and whether a subagent was asked.
type StopBlock struct {
	Outcome  string   `json:"outcome"` // used | confirmed | corrected | none | refused
	Paths    []string `json:"paths"`
	Shown    int      `json:"shown"`
	Subagent bool     `json:"subagent,omitempty"`
}

func (StopBlock) EventName() string { return "stop_block" }

// FeedbackSettle is one settle of the feedback journal: the shows it
// decided by outcome, and the used credits that came too late to attach.
type FeedbackSettle struct {
	Shows   int `json:"shows"`
	Credits int `json:"credits"`
	Misses  int `json:"misses"`
	Unknown int `json:"unknown"`
	Late    int `json:"late"`
}

type Gate struct {
	N        int    `json:"n"`
	Decision string `json:"decision"` // deny | allow
	Reason   string `json:"reason"`
}

type Retain struct {
	Document string `json:"document"`
	Items    int    `json:"items"`
	Status   string `json:"status"` // ok | queued | quarantined | failed
	MS       int    `json:"ms"`
}

// Attribution is one turn's project: the one it was filed under and the
// one the path rule gives (decision 0072). On main turns the path rule
// only runs in shadow; on subagent reports it is applied, and Base is the
// project the session's directory gave.
type Attribution struct {
	Turn     string `json:"turn"`
	Subagent bool   `json:"subagent"`
	Base     string `json:"base"`
	Applied  string `json:"applied"`
	PathRule string `json:"path_rule"`
	Source   string `json:"source"`
}

type HookFailure struct {
	Hook string `json:"hook"`
	Kind string `json:"kind"` // panic | fatal | timeout | invalid_output
	MS   int    `json:"ms"`
}

type Job struct {
	Name    string         `json:"name"`
	Status  string         `json:"status"`
	MS      int            `json:"ms"`
	Details map[string]any `json:"details,omitempty"`
}

// Dashboard is one run of backsight dashboard: its start (MS to listen)
// and its stop (MS of run time, Pages served under a session).
type Dashboard struct {
	Action string `json:"action"` // start | stop
	MS     int64  `json:"ms"`
	Pages  int64  `json:"pages"`
}

// Raw is an ad-hoc event for experiments and tools outside the A.4 list.
// The writer owns ts, v, event, session, project and binary_version: a
// field of Fields with one of those names is overwritten (set the session
// in the Writer's Common).
type Raw struct {
	Name   string
	Fields map[string]any
}

func (Prompt) EventName() string          { return "prompt" }
func (Outcome) EventName() string         { return "outcome" }
func (Reply) EventName() string           { return "reply" }
func (Briefing) EventName() string        { return "briefing" }
func (BriefingOutcome) EventName() string { return "briefing_outcome" }
func (Tool) EventName() string            { return "tool" }
func (Gate) EventName() string            { return "gate" }
func (CreditCheck) EventName() string     { return "credit_check" }
func (Credit) EventName() string          { return "credit" }
func (Retire) EventName() string          { return "retire" }
func (FeedbackSettle) EventName() string  { return "feedback_settle" }
func (Retain) EventName() string          { return "retain" }
func (HookFailure) EventName() string     { return "hook_failure" }
func (Attribution) EventName() string     { return "attribution" }
func (Job) EventName() string             { return "job" }
func (Dashboard) EventName() string       { return "dashboard" }
func (r Raw) EventName() string           { return r.Name }

// Config is the numeric settings of the day: the hash of Values and one
// key per setting (recall.<key>, feedback.<key>), emitted flat.
type Config struct {
	SHA256 string
	Values map[string]float64
}

func (Config) EventName() string { return "config" }

// MarshalJSON flattens: {"sha256": …, "recall.min_score": 0.5, …}.
func (c Config) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(c.Values)+1)
	for k, v := range c.Values {
		m[k] = v
	}
	m["sha256"] = c.SHA256
	return json.Marshal(m)
}
