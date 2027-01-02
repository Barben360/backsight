// Package config loads and validates config.toml (SPEC Appendix A.1).
package config

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pelletier/go-toml/v2"

	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
)

// SchemaVersion this binary reads and writes.
const SchemaVersion = 1

type Config struct {
	SchemaVersion int        `toml:"schema_version" json:"schema_version"`
	Server        Server     `toml:"server" json:"server"`
	Clients       Clients    `toml:"clients" json:"clients"`
	Projects      Projects   `toml:"projects" json:"projects"`
	Privacy       Privacy    `toml:"privacy" json:"privacy"`
	Components    Components `toml:"components" json:"components"`
	Recall        Recall     `toml:"recall" json:"recall"`
	LLM           LLM        `toml:"llm" json:"llm"`
	Embeddings    Embeddings `toml:"embeddings" json:"embeddings"`
	Network       Network    `toml:"network" json:"network"`
	Hooks         Hooks      `toml:"hooks" json:"hooks"`
	Retain        Retain     `toml:"retain" json:"retain"`
	Backup        Backup     `toml:"backup" json:"backup"`
	Update        Update     `toml:"update" json:"update"`
	Feedback      Feedback   `toml:"feedback" json:"feedback"`
	Terminal      Terminal   `toml:"terminal" json:"terminal"`

	// legacyClient: Clients.ClaudeCode.RetentionDays was read from the
	// [client] table of an older file, so errors name that key.
	legacyClient bool
}

// Terminal: how backsight looks at an interactive terminal (decision
// 0084). Logo is the splash's art: "braille" or "blocks"; any other text draws
// braille, never an error (a cosmetic key must not stop a command).
type Terminal struct {
	Logo string `toml:"logo" json:"logo"`
}

type Server struct {
	URL  string `toml:"url" json:"url"`
	Bank string `toml:"bank" json:"bank"`
	Mode string `toml:"mode" json:"mode"`
	// Role: "both" (this PC runs a coding tool, Claude Code or Codex, and,
	// in local mode, the server) or "server" (a host that only serves the
	// memory; no coding tool).
	Role       string `toml:"role" json:"role"`
	UIPort     int    `toml:"ui_port" json:"ui_port"`
	ComposeDir string `toml:"compose_dir" json:"compose_dir"`
	// Project is the Compose project name, and the prefix of its volume:
	// another name lets a second install run beside the first (tests).
	Project string `toml:"project" json:"project"`
	Digest  string `toml:"digest" json:"digest"` // empty: the binary's pin
	// Runtime runs the server: "" (docker, so a Docker install's file
	// never holds the key) or "native" (decision 0078).
	Runtime string `toml:"runtime" json:"runtime"`
	// StartOnSession: the SessionStart hook starts the native server's
	// supervisor when none runs. Setup sets it on Windows only when Task
	// Scheduler refused the server's task (decision 0080); elsewhere it
	// does nothing.
	StartOnSession bool `toml:"start_on_session" json:"start_on_session,omitempty"`
	// Timezone is the bank's zone (its default_timezone), an IANA name:
	// the zone the server shows memory times in when it consolidates,
	// reflects or lists observations. Empty (the default) leaves it to the
	// server (UTC unless set there); backsight never guesses it from the
	// host, since PCs in other zones share the bank (decision 0096 §10).
	Timezone string `toml:"timezone" json:"timezone,omitempty"`
}

// RuntimeKind is the server's runtime: "docker" or "native".
func (c Config) RuntimeKind() string {
	if c.Server.Runtime == "" {
		return "docker"
	}
	return c.Server.Runtime
}

// Values of server.role.
const (
	RoleBoth   = "both"
	RoleServer = "server"
)

// ServerOnly reports a host that only serves the memory (no coding tool).
func (c Config) ServerOnly() bool { return c.Server.Role == RoleServer }

// briefingABSalt keeps the A/B's draw apart from any other hash of a
// session id.
const briefingABSalt = "backsight briefing ab\x00"

// BriefingFor is the briefing session gets, and the A/B arm it drew ("",
// with recall.briefing_ab off): the first byte of SHA-256(salt, session
// id), even "model", odd "recent" (decision 0100 §4). A pure function of
// the id: no state, the same draw at a compaction, about even over many
// sessions.
func (r Recall) BriefingFor(session string) (briefing, arm string) {
	if !r.BriefingAB {
		return r.Briefing, ""
	}
	if sum := sha256.Sum256([]byte(briefingABSalt + session)); sum[0]%2 == 0 {
		return "model", "model"
	}
	return "recent", "recent"
}

// BriefingPages: some session may be served a briefing page, so the pages
// are kept and reconciled: briefing "model", or the A/B on.
func (r Recall) BriefingPages() bool { return r.Briefing == "model" || r.BriefingAB }

// Clients: one table per coding tool (harness) backsight wires, for what
// it keeps in that tool's own settings (issue 277). Claude Code's table
// was [client] before: Parse still reads that name, and the client
// migration 0100-clients-table moves it.
type Clients struct {
	ClaudeCode ClaudeCodeClient `toml:"claude_code" json:"claude_code"`
	// Codex has no key yet: an empty [clients.codex] table parses.
	Codex CodexClient `toml:"codex" json:"codex"`
	// Vibe has no key yet either: an empty [clients.vibe] table parses
	// (0104 D1). Like 0085's [clients.claude_code] lesson, an older binary
	// refuses the whole config over the unknown table (the strict decoder's
	// "unknown keys: clients.vibe"): the release notes and troubleshooting
	// tell a manual downgrader to remove the table first (block 10 carries
	// the note; there is no old name to rename back to, unlike [client]).
	Vibe VibeClient `toml:"vibe" json:"vibe"`
}

// ClaudeCodeClient is what backsight keeps in Claude Code's own settings
// (0052).
type ClaudeCodeClient struct {
	RetentionDays int `toml:"retention_days" json:"retention_days"` // cleanupPeriodDays floor; 0 = not managed
}

// CodexClient is what backsight keeps in Codex's own settings: nothing
// yet.
type CodexClient struct{}

// VibeClient is what backsight keeps in Mistral Vibe's own settings:
// nothing yet (0104 D1).
type VibeClient struct{}

// Key paths of Claude Code's retention floor: where it lives, and where a
// file written before the per-tool tables keeps it.
const (
	RetentionKey       = "clients.claude_code.retention_days"
	LegacyRetentionKey = "client.retention_days"
)

// legacyClient is the [client] table of a file written before the
// per-tool tables: Claude Code's, read as [clients.claude_code].
type legacyClient struct {
	RetentionDays *int `toml:"retention_days"`
}

// fileConfig is config.toml as decoded: Config and the older [client].
type fileConfig struct {
	Config
	Client *legacyClient `toml:"client"`
}

// retentionKey names Claude Code's retention floor as this file sets it.
func (c Config) retentionKey() string {
	if c.legacyClient {
		return LegacyRetentionKey
	}
	return RetentionKey
}

// SameValues reports whether a and b hold the same settings, whichever
// table name each read Claude Code's from.
func SameValues(a, b Config) bool {
	a.legacyClient, b.legacyClient = false, false
	return reflect.DeepEqual(a, b)
}

type Projects struct {
	Transverse []string `toml:"transverse" json:"transverse"`
	// OwnOwners: remote owners (host/owner, such as github.com/acme) whose
	// repositories are the user's own, besides the owner of the repository
	// a session starts in. A subagent's report goes to the own repository
	// its work is in (decision 0072); other repositories never count.
	OwnOwners []string `toml:"own_owners" json:"own_owners"`
	// DenyOwners: remote owners whose repositories are never the user's,
	// even when backsight learnt them from a session started in one.
	DenyOwners []string `toml:"deny_owners" json:"deny_owners"`
	// Aliases maps a folded project's name to the project it was folded
	// into (projects fold, decision 0098): every name decided for a send
	// or a scope goes through it. Flat: no value is also a key.
	Aliases map[string]string `toml:"aliases" json:"aliases,omitempty"`
}

// Canonical is name through the aliases: the project it was folded into,
// else name itself.
func (p Projects) Canonical(name string) string {
	if to, ok := p.Aliases[name]; ok {
		return to
	}
	return name
}

type Privacy struct {
	ExcludePaths []string `toml:"exclude_paths" json:"exclude_paths"`
	// SkipEntrypoints: transcript entrypoints (globs) whose records are never
	// retained, headless SDK runs by default (decision 0071 C1).
	SkipEntrypoints []string `toml:"skip_entrypoints" json:"skip_entrypoints"`
}

// DefaultSkipEntrypoints are the headless entrypoints kept out of memory
// by default (decision 0071 C1): Claude Code's Agent SDK runs (sdk-cli,
// sdk-ts, sdk-py), codex exec, and Codex's SDKs. Codex's are its
// originators at openai/codex 0d37c06 (0.167.0): codex exec sets
// codex_exec (codex-rs/exec/src/lib.rs), the TypeScript SDK codex_sdk_ts
// (sdk/typescript/src/exec.ts), codex-app-server-sdk is the app server's
// SDK, and codex_mcp_server is Codex run as a tool by another agent, whose
// own conversation already holds the work (both in the known originators
// of codex-rs/otel/src/metrics/tags.rs).
func DefaultSkipEntrypoints() []string {
	return []string{"sdk-*", "codex_exec", "codex_sdk_*", "codex-app-server-sdk", "codex_mcp_server"}
}

// SkipsEntrypoint reports whether records written under entrypoint ep stay
// out of memory. Records with no entrypoint (older transcripts) are kept.
func (p Privacy) SkipsEntrypoint(ep string) bool {
	if ep == "" {
		return false
	}
	for _, pat := range p.SkipEntrypoints {
		if ok, _ := path.Match(pat, ep); ok {
			return true
		}
	}
	return false
}

// Components say which integration pieces this install owns, so the product
// can run next to reference pieces during the migration milestones.
type Components struct {
	Read  bool `toml:"read" json:"read"`
	Write bool `toml:"write" json:"write"`
}

type Recall struct {
	MinScore       float64 `toml:"min_score" json:"min_score"`
	GlobalMinScore float64 `toml:"global_min_score" json:"global_min_score"` // per-prompt global hits (0046)
	PromptHits     int     `toml:"prompt_hits" json:"prompt_hits"`
	// PromptHitsMax: beyond PromptHits, up to this many memories on one
	// prompt when each extra one's reranker score is at least
	// PromptConfidentScore (issue 328). At PromptHits (the default since
	// issue 401) or below, it adds nothing (a config that raised
	// prompt_hits stays valid).
	PromptHitsMax        int     `toml:"prompt_hits_max" json:"prompt_hits_max"`
	PromptConfidentScore float64 `toml:"prompt_confident_score" json:"prompt_confident_score"`
	QueryChars           int     `toml:"query_chars" json:"query_chars"`
	PromptChars          int     `toml:"prompt_chars" json:"prompt_chars"`
	MinGap               int     `toml:"min_gap" json:"min_gap"`
	RecallMinChars       int     `toml:"recall_min_chars" json:"recall_min_chars"`
	ReminderMinChars     int     `toml:"reminder_min_chars" json:"reminder_min_chars"`
	QuietPrompts         int     `toml:"quiet_prompts" json:"quiet_prompts"`
	StickyMax            int     `toml:"sticky_max" json:"sticky_max"`
	StickyBypass         float64 `toml:"sticky_bypass" json:"sticky_bypass"`
	StickyWindowH        int     `toml:"sticky_window_h" json:"sticky_window_h"`
	ProjectBoost         float64 `toml:"project_boost" json:"project_boost"`
	SessionBudgetChars   int     `toml:"session_budget_chars" json:"session_budget_chars"`
	// Briefing: "model" (a per-project mental model the server keeps,
	// decision 0060) or "recent" (the 5 latest observations, E8).
	Briefing string `toml:"briefing" json:"briefing"`
	// BriefingAB: each session draws its briefing, "model" or "recent",
	// from its id instead of Briefing (decision 0100 §4; BriefingFor).
	BriefingAB bool `toml:"briefing_ab" json:"briefing_ab"`
	// BriefingRefreshInterval: the least time between two refreshes of a
	// briefing page by the server (decision 0083 C2); 0 is no floor.
	BriefingRefreshInterval Duration `toml:"briefing_refresh_interval" json:"briefing_refresh_interval"`
	// Families: search the projects worked on together with the current
	// one (computed on this machine from the recorded turns) in its
	// project scope, without its boost (decision 0072). Off until a recall
	// replay validates it.
	Families bool `toml:"families" json:"families"`
	// FailurePitfalls: when a tool call fails, recall the memories about that
	// failure and hand them to Claude (once per error signature). Off until a
	// replay shows it helps. Nothing writes this key: an older binary refuses
	// a config.toml with a key it does not know, so only the user sets it.
	FailurePitfalls bool `toml:"failure_pitfalls" json:"failure_pitfalls"`
	// StoreSimilarMinScore: the score (after boost) the most similar memory
	// needs to be shown in memory_store's answer (0083 C4).
	StoreSimilarMinScore float64 `toml:"store_similar_min_score" json:"store_similar_min_score"`
	// StoreCorrectionMinScore: the same bar for a note of kind correction,
	// lower, so the memories it may replace are shown and can be reported
	// outdated (issue 317).
	StoreCorrectionMinScore float64 `toml:"store_correction_min_score" json:"store_correction_min_score"`
	// DateTiebreak: memories whose reranker scores are this close rank
	// newer first, the boosts added after (decision 0096 §3); 0 is off.
	DateTiebreak float64 `toml:"date_tiebreak" json:"date_tiebreak"`
	// PromptSkipKinds: a memory whose every known kind is listed is left
	// out of the recalls injected unasked (prompt, failure), never
	// out of searches or the briefing (decision 0096 §3); [] is off, the
	// default: on the nDCG@3 replay the states it left out were mostly
	// current and useful (issue 391).
	PromptSkipKinds []string `toml:"prompt_skip_kinds" json:"prompt_skip_kinds"`
}

// MemoryKinds are the kinds the bank tags facts with (internal/server's
// kind label; internal/retain.Kinds, the kinds a note can have, is the same
// but plan; a test keeps the three in step), which recall.prompt_skip_kinds
// may name.
var MemoryKinds = []string{"decision", "correction", "convention", "pitfall", "state", "lesson", "plan"}

// FailurePitfallsKey names Recall.FailurePitfalls for messages: client
// install wires PostToolUseFailure only when it is true, and the wiring
// drift names it when it flipped since (decision 0083 C9).
const FailurePitfallsKey = "recall.failure_pitfalls"

type LLM struct {
	Provider string `toml:"provider" json:"provider"`
	Model    string `toml:"model" json:"model"`
	BaseURL  string `toml:"base_url" json:"base_url"`
	// ReasoningEffort is explicit only for the recognized Mistral 5 models.
	// Empty omits the native setting and lets the server use its default.
	ReasoningEffort string `toml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	// Prices per million tokens; 0 uses the binary's table (decision 0051).
	PriceInput  float64 `toml:"price_input" json:"price_input"`
	PriceCached float64 `toml:"price_cached" json:"price_cached"`
	PriceOutput float64 `toml:"price_output" json:"price_output"`
	Currency    string  `toml:"currency" json:"currency"`
}

type Embeddings struct {
	Preset string `toml:"preset" json:"preset"`
}

type Network struct {
	Exposure        string `toml:"exposure" json:"exposure"`
	BindIP          string `toml:"bind_ip" json:"bind_ip"`
	BreakerFailures int    `toml:"breaker_failures" json:"breaker_failures"`
	BreakerPauseMin int    `toml:"breaker_pause_min" json:"breaker_pause_min"`
}

type Hooks struct {
	SubagentSkip []string `toml:"subagent_skip" json:"subagent_skip"`
	// SubagentReportMinChars: a subagent's final report shorter than this
	// (in characters, trimmed) is not sent, unless it holds a URL or an
	// issue or pull request reference (decision 0083 C3); jobs maintain
	// purges the stored ones that fail the same gate. 0 sends every one.
	SubagentReportMinChars int `toml:"subagent_report_min_chars" json:"subagent_report_min_chars"`
	OutboxWarnMB           int `toml:"outbox_warn_mb" json:"outbox_warn_mb"`
	OutboxMaxMB            int `toml:"outbox_max_mb" json:"outbox_max_mb"`
}

// Retain: when a session's turns are sent. Nothing writes this table: an
// older binary refuses a config.toml with a key it does not know, so only
// the user sets it.
type Retain struct {
	// AppendMinChars, AppendMaxWait: an append to a conversation document
	// the server already has waits until this much rendered text is
	// pending, or its document's last send is this old (a Go duration,
	// "6h") with the turns settled or long-open (decision 0083 C1). 0 for
	// either: every append goes out as before. AppendMinChars defaults to
	// 30,000, the bank's retain_chunk_size: each append then carries at
	// least one whole chunk, not a rework of the tail one (decision 0083
	// set 20,000; the replay of this author's sessions measured -69 % of
	// appends at 20,000 and -75 % at 30,000).
	AppendMinChars int    `toml:"append_min_chars" json:"append_min_chars"`
	AppendMaxWait  string `toml:"append_max_wait" json:"append_max_wait"`
}

// AppendMaxWaitDuration is AppendMaxWait parsed; 0 when it does not parse
// (Validate refuses it).
func (r Retain) AppendMaxWaitDuration() time.Duration {
	d, err := time.ParseDuration(r.AppendMaxWait)
	if err != nil || d < 0 {
		return 0
	}
	return d
}

type Backup struct {
	Enabled    bool   `toml:"enabled" json:"enabled"`
	Dir        string `toml:"dir" json:"dir"`
	Recipient  string `toml:"recipient" json:"recipient"`
	KeepDaily  int    `toml:"keep_daily" json:"keep_daily"`
	KeepWeekly int    `toml:"keep_weekly" json:"keep_weekly"`
}

// Update: where releases come from and which ones count (SPEC §11.7,
// decision 0067).
type Update struct {
	AutoApply bool `toml:"auto_apply" json:"auto_apply"`
	// Source: "" = the GitHub releases of Barben360/backsight; else an
	// absolute path to a local release directory (internal/release.Dir).
	Source string `toml:"source" json:"source"`
	// Prereleases: offer pre-releases even when the installed version is a
	// stable one.
	Prereleases bool `toml:"prereleases" json:"prereleases"`
}

// Feedback: what Claude reports using from the memories shown to it, and
// how long that counts. Nothing writes this table: an older binary refuses
// a config.toml with a key it does not know, so only the user sets it.
type Feedback struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	// ConfidentRank: an unused memory shown at this rank or better counts
	// as a miss.
	ConfidentRank int `toml:"confident_rank" json:"confident_rank"`
	// Half-lives of misses and credits in days; 0: they never fade.
	MissHalfLifeDays   int `toml:"miss_half_life_days" json:"miss_half_life_days"`
	CreditHalfLifeDays int `toml:"credit_half_life_days" json:"credit_half_life_days"`
	// StopCheck: when the end of a turn asks Claude to report what it used
	// ("always", "cited" or "off").
	StopCheck string `toml:"stop_check" json:"stop_check"`
	// MaxRetirements: the most memories Claude may report wrong or
	// outdated in one session, an observation counting once however many
	// of its source facts are retired; 0: none.
	MaxRetirements int `toml:"max_retirements" json:"max_retirements"`
	// StaleShows: memory stale lists a memory shown this many times or
	// more and never used.
	StaleShows int `toml:"stale_shows" json:"stale_shows"`
	// BoostWeight (k), PriorCredits (α), PriorMisses (β): recall adds
	// k × ((credits + α) / (credits + misses + α + β) − α / (α + β)) to
	// a memory's score; k = 0 turns it off.
	BoostWeight  float64 `toml:"boost_weight" json:"boost_weight"`
	PriorCredits float64 `toml:"prior_credits" json:"prior_credits"`
	PriorMisses  float64 `toml:"prior_misses" json:"prior_misses"`
	// ShareLedger: this machine's counts go to the user's server for the
	// other machines, and theirs come back; false: neither.
	ShareLedger bool `toml:"share_ledger" json:"share_ledger"`
	// CrossProjectRetire: Claude may retire a wrong or outdated memory of
	// any project shown in the session, its correction stored in that
	// memory's project (the default again since decision 0092, after 0089
	// P1 turned it off); false: only the session's project, the transverse
	// pool and the projects it links, so a session that read hostile text
	// cannot retire other projects' memories. Read from config.toml only:
	// a repository's .backsight.toml never sets it.
	CrossProjectRetire bool `toml:"cross_project_retire" json:"cross_project_retire"`
	// StatesCheck: what jobs tick does with the delivered-state memories
	// GitHub contradicts (an item they say is still open was merged or
	// closed, a change they say is unreleased is in a release): "list"
	// checks and records them for doctor and memory states, "retire"
	// (the default, DefaultStatesCheck) also retires the state-only ones
	// (reversible with forget --restore) and lists the plans GitHub
	// settled, "off" checks nothing (decision 0096 §4).
	StatesCheck string `toml:"states_check" json:"states_check"`
}

// DefaultStatesCheck is feedback.states_check's default: retire, since the
// hand-checked list run on issue 368 (decision 0096 §4's gate).
const DefaultStatesCheck = "retire"

// DefaultBank is the memory bank setup and server install write into a new
// config.toml (with DefaultBank-docs and DefaultBank-control). LegacyBank
// is what installs before v0.1.4-m5 use, and what a config.toml without
// server.bank still means, so that no binary ever points an older install
// at a new, empty bank: bank rename (update apply runs it) moves the bank
// and writes the new name.
const (
	DefaultBank = "backsight"
	LegacyBank  = "claude-memory"
)

// Default is the Appendix A.1 configuration for these directories and home.
func Default(d paths.Dirs, home string) Config {
	return Config{
		SchemaVersion: SchemaVersion,
		Server: Server{URL: "http://127.0.0.1:8888", Bank: LegacyBank, Mode: "local", Role: RoleBoth,
			UIPort: 9999, ComposeDir: filepath.Join(d.Data, "server"), Project: "backsight"},
		Projects:   Projects{Transverse: []string{".claude", filepath.Base(home)}},
		Privacy:    Privacy{ExcludePaths: []string{}, SkipEntrypoints: DefaultSkipEntrypoints()},
		Components: Components{Read: true, Write: true},
		Recall: Recall{MinScore: 0.5, GlobalMinScore: 0.6, StoreSimilarMinScore: 0.8, StoreCorrectionMinScore: 0.6, PromptHits: 3, PromptHitsMax: 3, PromptConfidentScore: 0.8, QueryChars: 300, PromptChars: 1500, MinGap: 3,
			RecallMinChars: 60, ReminderMinChars: 40, QuietPrompts: 3, StickyMax: 3, StickyBypass: 0.97,
			StickyWindowH: 24, ProjectBoost: 0.05, SessionBudgetChars: 6000, Briefing: "model", BriefingRefreshInterval: Hours(6),
			DateTiebreak: 0.01, PromptSkipKinds: []string{}},
		LLM:        LLM{Provider: "deepseek", Model: "deepseek-flash", Currency: "USD"},
		Embeddings: Embeddings{Preset: "multilingual"},
		Network:    Network{Exposure: "loopback", BreakerFailures: 3, BreakerPauseMin: 5},
		Hooks:      Hooks{SubagentSkip: []string{"Explore", "statusline-setup", "claude-code-guide"}, SubagentReportMinChars: 400, OutboxWarnMB: 50, OutboxMaxMB: 500},
		Retain:     Retain{AppendMinChars: 30_000, AppendMaxWait: "6h"},
		Backup:     Backup{Enabled: true, Dir: filepath.Join(d.Data, "backups"), KeepDaily: 7, KeepWeekly: 4},
		Feedback: Feedback{Enabled: true, ConfidentRank: 2, MissHalfLifeDays: 90, CreditHalfLifeDays: 365, StopCheck: "always", MaxRetirements: 10, StaleShows: 10,
			BoostWeight: 0.1, PriorCredits: 3, PriorMisses: 9, ShareLedger: true, CrossProjectRetire: true, StatesCheck: DefaultStatesCheck},
		Terminal: Terminal{Logo: "braille"},
	}
}

// Load reads path over the defaults. Unknown keys and invalid values are
// refused with their key path; a missing file returns an fs.ErrNotExist error.
func Load(path string, d paths.Dirs, home string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Default(d, home), err
	}
	return Parse(raw, path, d, home)
}

// Parse is Load on bytes already read; path names them in errors.
func Parse(raw []byte, path string, d paths.Dirs, home string) (Config, error) {
	fc := fileConfig{Config: Default(d, home)}
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(&fc)
	cfg := fc.Config
	if err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			var keys []string
			for _, e := range strict.Errors {
				row, _ := e.Position()
				keys = append(keys, fmt.Sprintf("%s (line %d)", strings.Join(e.Key(), "."), row))
			}
			return cfg, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(keys, ", "))
		}
		var de *toml.DecodeError
		if errors.As(err, &de) {
			row, col := de.Position()
			key := strings.Join(de.Key(), ".")
			if key != "" {
				key += ": "
			}
			return cfg, fmt.Errorf("%s:%d:%d: %s%s", path, row, col, key, de.Error())
		}
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	if fc.Client != nil && fc.Client.RetentionDays != nil {
		legacy := *fc.Client.RetentionDays
		var probe struct {
			Clients struct {
				ClaudeCode struct {
					RetentionDays *int `toml:"retention_days"`
				} `toml:"claude_code"`
			} `toml:"clients"`
		}
		_ = toml.Unmarshal(raw, &probe) // decoded strictly above
		switch cur := probe.Clients.ClaudeCode.RetentionDays; {
		case cur == nil:
			cfg.Clients.ClaudeCode.RetentionDays, cfg.legacyClient = legacy, true
		case *cur != legacy:
			return cfg, fmt.Errorf("%s: %s = %d and %s = %d disagree: keep %s only ([client] is its older name)",
				path, LegacyRetentionKey, legacy, RetentionKey, *cur, RetentionKey)
		}
	}
	if cfg.SchemaVersion < 1 {
		return cfg, fmt.Errorf("%s: schema_version must be ≥ 1, got %d", path, cfg.SchemaVersion)
	}
	if cfg.SchemaVersion > SchemaVersion {
		return cfg, fmt.Errorf("%s: schema_version %d was written by a newer backsight (this one reads %d)", path, cfg.SchemaVersion, SchemaVersion)
	}
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Validate reports every invalid value, each with its key path, for this
// machine.
func (c Config) Validate() error { return c.ValidateOn(runtime.GOOS, runtime.GOARCH) }

// NativeRefusal is why the native runtime refuses a platform other than
// linux-amd64 and windows-amd64 (decision 0080).
const NativeRefusal = "the native runtime runs on Linux x86_64 and Windows x86_64 only in this release"

// NativeOn reports whether the native runtime runs on goos/goarch.
func NativeOn(goos, goarch string) bool {
	return goarch == "amd64" && (goos == "linux" || goos == "windows")
}

// NativeServerOnly refuses the native runtime on a server-only host: such a
// host serves other PCs, and the native runtime is loopback only in this
// release (decision 0078's non-goal: no private exposure on native).
const NativeServerOnly = "a server-only host serves other PCs, which the native runtime cannot yet (loopback only): use the docker runtime there"

// ValidateOn is Validate for a machine of goos and goarch.
func (c Config) ValidateOn(goos, goarch string) error {
	var errs []error
	bad := func(key, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{key}, args...)...))
	}
	oneOf := func(key, v string, allowed ...string) {
		if !slices.Contains(allowed, v) {
			bad(key, "%q is not one of %v", v, allowed)
		}
	}
	atLeast := func(key string, v, minimum int) {
		if v < minimum {
			bad(key, "must be ≥ %d, got %d", minimum, v)
		}
	}
	unit := func(key string, v float64) {
		if v < 0 || v > 1 {
			bad(key, "must be within [0, 1], got %v", v)
		}
	}

	oneOf("server.mode", c.Server.Mode, "local", "remote")
	oneOf("server.role", c.Server.Role, RoleBoth, RoleServer)
	if c.Server.Role == RoleServer && c.Server.Mode == "remote" {
		bad("server.role", "a server-only host runs its server locally (server.mode = \"local\")")
	}
	switch u, err := url.Parse(c.Server.URL); {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		bad("server.url", "is not an http(s) URL with a host")
	case u.User != nil:
		bad("server.url", "must not carry credentials (the API key lives in secrets.toml)")
	}
	if c.Server.Mode == "local" {
		if u, err := url.Parse(c.Server.URL); err == nil && u.Host != "" && u.Port() == "" {
			bad("server.url", "local mode needs an explicit port (the API port to publish)")
		}
	}
	if c.Server.UIPort < 1 || c.Server.UIPort > 65535 {
		bad("server.ui_port", "must be within [1, 65535], got %d", c.Server.UIPort)
	} else if p, err := c.APIPort(); err == nil && p == c.Server.UIPort {
		bad("server.ui_port", "must differ from the API port %d", p)
	}
	if !projectRE.MatchString(c.Server.Project) {
		bad("server.project", "%q: lowercase letters, digits, - and _, starting with a letter or digit", c.Server.Project)
	}
	if d := c.Server.Digest; d != "" && !digestRE.MatchString(d) {
		bad("server.digest", "%q is not empty or sha256:<64 hex>", d)
	}
	if z := c.Server.Timezone; z != "" {
		if _, err := time.LoadLocation(z); err != nil || z == "Local" {
			bad("server.timezone", "%q is not an IANA zone name such as Europe/Paris", z)
		}
	}
	oneOf("server.runtime", c.Server.Runtime, "", "docker", "native")
	if c.Server.Runtime == "native" {
		if !NativeOn(goos, goarch) {
			bad("server.runtime", NativeRefusal)
		}
		if c.Network.Exposure == "private" {
			errs = append(errs, errors.New(`server.runtime = "native" serves this PC only (loopback) in this release: private exposure needs the docker runtime`))
		}
		if c.Server.Role == RoleServer {
			bad("server.role", NativeServerOnly)
		}
	}
	switch c.Server.Bank {
	case "":
		bad("server.bank", "must not be empty")
	case ".", "..":
		bad("server.bank", "%q is not a bank id", c.Server.Bank)
	}
	if len(c.Projects.Transverse) == 0 || c.Projects.Transverse[0] == "" {
		bad("projects.transverse", "needs at least one alias (the first is canonical)")
	}
	if why := c.Projects.aliasesProblem(); why != "" {
		bad("projects.aliases", "%s", why)
	}
	for key, list := range map[string][]string{"projects.own_owners": c.Projects.OwnOwners, "projects.deny_owners": c.Projects.DenyOwners} {
		for _, o := range list {
			if n := project.NormaliseRemote(o); n == "" || !strings.Contains(strings.Trim(n, "/"), "/") {
				bad(key, "%q is not a host and owner, such as github.com/acme", o)
			}
		}
	}
	for _, pat := range c.Privacy.SkipEntrypoints {
		if _, err := path.Match(pat, ""); err != nil || pat == "" {
			bad("privacy.skip_entrypoints", "%q is not a valid pattern", pat)
		}
	}
	r := c.Recall
	unit("recall.min_score", r.MinScore)
	unit("recall.global_min_score", r.GlobalMinScore)
	unit("recall.store_similar_min_score", r.StoreSimilarMinScore)
	unit("recall.store_correction_min_score", r.StoreCorrectionMinScore)
	unit("recall.sticky_bypass", r.StickyBypass)
	unit("recall.project_boost", r.ProjectBoost)
	unit("recall.prompt_confident_score", r.PromptConfidentScore)
	unit("recall.date_tiebreak", r.DateTiebreak)
	for _, k := range r.PromptSkipKinds {
		if !slices.Contains(MemoryKinds, k) {
			bad("recall.prompt_skip_kinds", "%q is not one of the kinds %v", k, MemoryKinds)
		}
	}
	if r.Briefing != "model" && r.Briefing != "recent" {
		bad("recall.briefing", "%q: \"model\" or \"recent\"", r.Briefing)
	}
	if r.BriefingRefreshInterval.d < 0 {
		bad("recall.briefing_refresh_interval", "%s: 0 (no floor) or more", r.BriefingRefreshInterval)
	}
	for key, v := range map[string]int{"recall.prompt_hits": r.PromptHits, "recall.prompt_hits_max": r.PromptHitsMax, "recall.query_chars": r.QueryChars,
		"recall.prompt_chars": r.PromptChars, "recall.sticky_max": r.StickyMax, "recall.sticky_window_h": r.StickyWindowH,
		"recall.session_budget_chars": r.SessionBudgetChars} {
		atLeast(key, v, 1)
	}
	for key, v := range map[string]int{"recall.min_gap": r.MinGap, "recall.recall_min_chars": r.RecallMinChars,
		"recall.reminder_min_chars": r.ReminderMinChars, "recall.quiet_prompts": r.QuietPrompts} {
		atLeast(key, v, 0)
	}
	if c.LLM.Provider == "" {
		bad("llm.provider", "must not be empty")
	}
	if err := ValidMistralReasoningEffort(c.LLM.Model, c.LLM.ReasoningEffort); err != nil {
		bad("llm.reasoning_effort", "%v", err)
	}
	for key, v := range map[string]float64{"llm.price_input": c.LLM.PriceInput, "llm.price_cached": c.LLM.PriceCached, "llm.price_output": c.LLM.PriceOutput} {
		if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			bad(key, "must be a number ≥ 0, got %v", v)
		}
	}
	oneOf("embeddings.preset", c.Embeddings.Preset, "multilingual", "english")
	oneOf("network.exposure", c.Network.Exposure, "loopback", "private")
	if c.Network.Exposure == "private" {
		if ip := net.ParseIP(c.Network.BindIP); ip == nil || !isPrivate(ip) {
			bad("network.bind_ip", "%q must be a private (LAN or tailnet) address for private exposure", c.Network.BindIP)
		}
	}
	atLeast("network.breaker_failures", c.Network.BreakerFailures, 1)
	atLeast("network.breaker_pause_min", c.Network.BreakerPauseMin, 1)
	atLeast("hooks.subagent_report_min_chars", c.Hooks.SubagentReportMinChars, 0)
	atLeast("hooks.outbox_warn_mb", c.Hooks.OutboxWarnMB, 1)
	if c.Hooks.OutboxWarnMB > c.Hooks.OutboxMaxMB {
		bad("hooks.outbox_warn_mb", "(%d) must not exceed hooks.outbox_max_mb (%d)", c.Hooks.OutboxWarnMB, c.Hooks.OutboxMaxMB)
	}
	atLeast("retain.append_min_chars", c.Retain.AppendMinChars, 0)
	if d, err := time.ParseDuration(c.Retain.AppendMaxWait); err != nil || d < 0 {
		bad("retain.append_max_wait", "%q is not a duration ≥ 0, such as \"6h\" or \"90m\"", c.Retain.AppendMaxWait)
	}
	atLeast(c.retentionKey(), c.Clients.ClaudeCode.RetentionDays, 0)
	atLeast("backup.keep_daily", c.Backup.KeepDaily, 1) // 0 would prune the backup just written
	atLeast("backup.keep_weekly", c.Backup.KeepWeekly, 0)
	// A relative directory would follow whatever directory a command runs
	// from (a hook, a timer, the shell): never the same server or backups.
	for key, v := range map[string]string{"server.compose_dir": c.Server.ComposeDir, "backup.dir": c.Backup.Dir} {
		if !filepath.IsAbs(v) {
			bad(key, "%q must be an absolute directory path", v)
		}
	}
	atLeast("feedback.confident_rank", c.Feedback.ConfidentRank, 1)
	atLeast("feedback.miss_half_life_days", c.Feedback.MissHalfLifeDays, 0)
	atLeast("feedback.credit_half_life_days", c.Feedback.CreditHalfLifeDays, 0)
	oneOf("feedback.stop_check", c.Feedback.StopCheck, "always", "cited", "off")
	oneOf("feedback.states_check", c.Feedback.StatesCheck, "list", "retire", "off")
	atLeast("feedback.max_retirements", c.Feedback.MaxRetirements, 0)
	atLeast("feedback.stale_shows", c.Feedback.StaleShows, 1)
	if c.Feedback.BoostWeight < 0 {
		bad("feedback.boost_weight", "must be ≥ 0, got %v", c.Feedback.BoostWeight)
	}
	for key, v := range map[string]float64{"feedback.prior_credits": c.Feedback.PriorCredits, "feedback.prior_misses": c.Feedback.PriorMisses} {
		if v <= 0 {
			bad(key, "must be > 0, got %v", v)
		}
	}
	if c.Update.Source != "" && !filepath.IsAbs(c.Update.Source) {
		bad("update.source", "%q must be empty (GitHub releases) or an absolute directory path", c.Update.Source)
	}
	slices.SortFunc(errs, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(errs...)
}

var (
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
)

// APIPort is the port of server.url, explicit or the scheme's default.
func (c Config) APIPort() (int, error) {
	u, err := url.Parse(c.Server.URL)
	if err != nil {
		return 0, err
	}
	p := u.Port()
	switch {
	case p != "":
	case u.Scheme == "https":
		p = "443"
	default:
		p = "80"
	}
	return strconv.Atoi(p)
}

// Tailnet ranges: Tailscale gives its machines addresses in 100.64.0.0/10
// (CGNAT) and fd7a:115c:a1e0::/48.
var (
	cgnat    = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}
	tailnet6 = &net.IPNet{IP: net.ParseIP("fd7a:115c:a1e0::"), Mask: net.CIDRMask(48, 128)}
)

// IsTailnet reports whether ip is a tailnet address, where traffic is
// encrypted between machines (a LAN address carries it in clear).
func IsTailnet(ip net.IP) bool { return cgnat.Contains(ip) || tailnet6.Contains(ip) }

func isPrivate(ip net.IP) bool { return ip.IsPrivate() || cgnat.Contains(ip) }

// aliasesProblem says why projects.aliases cannot hold (decision 0098),
// "" when it can: one-line names of at most 64 characters, flat (no value
// is also a key, so no chain and no cycle), never the transverse pool.
func (p Projects) aliasesProblem() string {
	keys := make([]string, 0, len(p.Aliases))
	for k := range p.Aliases {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		v := p.Aliases[k]
		for _, n := range []string{k, v} {
			switch {
			case !ProjectName(n):
				return fmt.Sprintf("%q: a project name is one line of 1 to 64 characters, no control characters", n)
			case n == TransverseKeyword || slices.Contains(p.Transverse, n):
				return fmt.Sprintf("%q is the transverse pool: it is never folded nor folded into", n)
			}
		}
		if k == v {
			return fmt.Sprintf("%q is folded into itself", k)
		}
		if _, chained := p.Aliases[v]; chained {
			return fmt.Sprintf("%q is folded into %q, which is folded too: fold it into %q directly", k, v, p.Aliases[v])
		}
	}
	return ""
}

// TransverseKeyword names the transverse pool whatever its aliases.
const TransverseKeyword = "transverse"

// ProjectName reports whether p can be a project name: one line of 1 to
// 64 characters, no control characters, no surrounding blanks.
func ProjectName(p string) bool {
	if p == "" || strings.TrimSpace(p) != p || len([]rune(p)) > 64 {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
