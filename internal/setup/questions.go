// Package setup holds the onboarding wizard's deterministic parts: its
// questions and how answers resolve them (decision 0064), its pre-flight
// checks (SPEC §11.3 step 1) and its run record. The command that drives
// the steps lives in package cli.
package setup

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
)

// Option is one value a question accepts.
type Option struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Cost   string `json:"cost,omitempty"`
	Caveat string `json:"caveat,omitempty"`
}

// Question is one choice setup needs (SPEC §11.2 question schema).
type Question struct {
	ID          string   `json:"id"`
	Prompt      string   `json:"prompt"`
	Options     []Option `json:"options,omitempty"`
	Free        bool     `json:"free_text,omitempty"` // values outside Options are accepted
	Default     string   `json:"default,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	// Required: --non-interactive does not take the default; the user
	// must answer (the provider decides which key is needed, consent is
	// the go).
	Required bool `json:"required,omitempty"`
	// Value is the resolved answer, "" while unanswered; Source says where
	// it came from: answer | saved | config | default.
	Value  string `json:"value,omitempty"`
	Source string `json:"source,omitempty"`
}

// Asked reports whether the user still has to answer q.
func (q Question) Asked() bool { return q.Value == "" && q.Source == "" }

// MarshalJSON adds "asked" to the schema.
func (q Question) MarshalJSON() ([]byte, error) {
	type plain Question
	return json.Marshal(struct {
		plain
		Asked bool `json:"asked"`
	}{plain(q), q.Asked()})
}

// Preset is a provider's model and what it costs and risks (SPEC §12).
type Preset struct {
	ID                       string // setup answer id; empty means Provider
	Provider, Model, BaseURL string // native Hindsight configuration
	Label, Cost, Caveat      string
	// ModelOptions are the models setup offers, the default first; empty
	// offers Model alone.
	ModelOptions []Option
}

// previewCaveat is what choosing a Mistral Public Preview model means, shown
// beside the provider and each such model before anything is picked.
const previewCaveat = "Public Preview, not GA: Mistral may use your inputs and outputs for training, with no data-collection opt-out and no ZDR (Zero Data Retention) (" + consent.PreviewNoticeURL + ")"

// AnswerID is the value setup accepts for this preset, which need not be
// Hindsight's native provider id.
func (p Preset) AnswerID() string {
	if p.ID != "" {
		return p.ID
	}
	return p.Provider
}

// Presets are the providers setup offers, recommended first. Any other
// Hindsight provider id is accepted as free text (listed, untested).
var Presets = []Preset{
	{Provider: "deepseek", Model: "deepseek-flash", Label: "DeepSeek API", Cost: "the cheapest provider tested: $0.15 per million input tokens off-peak, twice that at peak hours",
		Caveat: "DeepSeek processes and stores data in the People's Republic of China (https://cdn.deepseek.com/policies/en-US/deepseek-privacy-policy.html)"},
	{Provider: "anthropic", Model: "claude-haiku-5-5", Label: "Anthropic API key, or an Anthropic-compatible URL"},
	{Provider: "openai", Model: "gpt-6-luna", Label: "OpenAI API key, or an OpenAI-compatible URL"},
	{ID: "mistral", Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1", Label: "Mistral API key",
		Caveat: "the default model, Mistral 5 Flash, is a " + previewCaveat + "; Mistral Small 4 (model mistral-small-2603) is GA",
		ModelOptions: []Option{
			{Value: "mistral-5-flash", Label: "Mistral 5 Flash, the mistral preset", Cost: "$0.21 per million input tokens, $0.60 output", Caveat: previewCaveat},
			{Value: "mistral-5-nano", Label: "Mistral 5 Nano, half Flash's price", Cost: "$0.105 per million input tokens, $0.30 output", Caveat: previewCaveat},
			{Value: "mistral-small-2603", Label: "Mistral Small 4 (GA)", Cost: "$0.15 per million input tokens, $0.60 output"},
		}},
	{Provider: "ollama", Model: "qwen3:8b", BaseURL: "http://host.docker.internal:11434", Label: "Ollama on this machine (private, lower quality)",
		Caveat: "an 8B model writes wordier facts, some only true for a while, and takes about 2 min per part of a session on CPU; 3B and smaller models fail"},
	{Provider: "claude-code", Model: "claude-haiku-5-5", Label: "Your Claude subscription (claude setup-token)",
		Caveat: "Anthropic's terms say developers \"may not collect, store, or intermediate Claude.ai credentials or session tokens\" " +
			"(https://code.claude.com/docs/en/legal-and-compliance); this lane stores your token for the server, and Anthropic may restrict an account without notice. " +
			"An Anthropic API key (provider anthropic) is recommended instead. Usage counts against your plan"},
}

// PresetFor returns the preset with answerID, false for an answer setup does
// not list. Lookup never uses the native provider: Mistral and OpenAI share
// Hindsight's openai provider but have distinct setup identities.
func PresetFor(answerID string) (Preset, bool) {
	for _, p := range Presets {
		if p.AnswerID() == answerID {
			return p, true
		}
	}
	return Preset{}, false
}

// NormalizeProvider maps a setup answer id and its overrides to the native
// Hindsight provider, model and base URL. Empty overrides select the preset's
// defaults; an unlisted answer remains free text. Writers that distinguish an
// explicitly empty override from an omitted one restore it afterwards.
func NormalizeProvider(answerID, model, baseURL string) (provider, normalizedModel, normalizedBase string) {
	provider, normalizedModel, normalizedBase = answerID, model, baseURL
	preset, ok := PresetFor(answerID)
	if !ok {
		return provider, normalizedModel, normalizedBase
	}
	provider = preset.Provider
	if normalizedModel == "" {
		normalizedModel = preset.Model
	}
	if normalizedBase == "" {
		normalizedBase = preset.BaseURL
	}
	return provider, normalizedModel, normalizedBase
}

// IdentityForConfig maps a native LLM triple back to its setup answer id and
// normalized endpoint host. Mistral requires both native openai and Mistral's
// host; a model name alone never claims an arbitrary endpoint.
func IdentityForConfig(llm config.LLM) (answerID, normalizedBaseHost string) {
	answerID, normalizedBaseHost = llm.Provider, baseURLHost(llm.BaseURL)
	if llm.Provider == "openai" && normalizedBaseHost == "api.mistral.ai" {
		answerID = "mistral"
	}
	return answerID, normalizedBaseHost
}

// baseURLHost is the comparison form of an endpoint host: lowercase, without
// a port or a final root dot. A bare host/path is accepted as a convenience.
func baseURLHost(raw string) string {
	return config.BaseURLHost(raw)
}

// ProviderChangeInvalidates reports the saved answers that belong to the old
// provider identity and must not become defaults for a new one.
func ProviderChangeInvalidates(answerID string) bool {
	switch answerID {
	case "model", "base_url", "ack_subscription", "ack_preview":
		return true
	}
	return false
}

// SubscriptionQuestion is the acknowledgement of extracting with a Claude
// subscription. A client's sends and backfill are extracted on its host's
// subscription: the same terms, worded for the host when remote. Setup asks
// it, and so does connect in its plan, before anything changes.
func SubscriptionQuestion(remote bool) Question {
	prompt := "Extracting with your Claude subscription: "
	if remote {
		prompt = "The server's host extracts with its Claude subscription, this PC's sessions included: "
	}
	preset, _ := PresetFor("claude-code")
	return Question{ID: "ack_subscription", Prompt: prompt + preset.Caveat + ". Backfill of past sessions stays off unless you also answer backfill=yes. Accept?",
		Options: []Option{{Value: "yes", Label: "I accept"}}, Required: true}
}

// PreviewQuestion is the informed acknowledgment of Mistral Public Preview
// extraction. One builder words local setup and a remote host's notice the
// same way; historical sends always need their own separate answer.
func PreviewQuestion(remote bool) Question {
	return previewQuestion(remote, consent.PreviewTermsVersion, consent.PreviewNoticeURL)
}

// ClientPreviewQuestion is PreviewQuestion for a client joining a host, with
// the terms the host's token names.
func ClientPreviewQuestion(termsVersion, noticeURL string) Question {
	return previewQuestion(true, termsVersion, noticeURL)
}

func previewQuestion(remote bool, termsVersion, noticeURL string) Question {
	prompt := "Extracting with Mistral Public Preview: "
	if remote {
		prompt = "The server's host extracts with Mistral Public Preview, this PC's existing memories and future sessions included: "
	}
	prompt += "the terms (" + noticeURL + ", as of " + termsVersion + ") allow possible training use and provide no data-collection opt-out and no ZDR (Zero Data Retention). " +
		"Model lifecycle: " + consent.PreviewLifecycleURL + ". Existing memories and future ordinary operation are included. " +
		"Historical backfill (backfill=yes) and import (import=yes) each need a separate explicit yes. Accept?"
	return Question{ID: "ack_preview", Prompt: prompt, Options: []Option{{Value: "yes", Label: "I accept"}}, Required: true}
}

// RecommendedRetention keeps transcripts ten years (decision 0041).
const RecommendedRetention = "3650"

// Inputs are what resolves the questions, strongest first: an existing
// config (adoption, decision 0064), then answers, then answers saved by an
// earlier run, then defaults.
type Inputs struct {
	Config  *config.Config // nil: no config.toml yet
	Answers map[string]string
	Saved   map[string]string
	// PreviewConsent is the recorded scope for this host/server, when one
	// exists. ConsentEpoch is the current credential epoch; empty reuses the
	// recorded epoch until active host rotation supplies one.
	PreviewConsent *consent.Record
	ConsentEpoch   string
	// ReferencePieces counts the reference pieces wired into Claude Code.
	ReferencePieces int
	// Backfill estimates the sessions backfill would send for a model, per
	// coding tool it covers, and the cost to show, given the tools this
	// setup wires (claude, codex, vibe); 0 sessions: no backfill question.
	Backfill func(model string, claude, codex, vibe bool) Backlog
	// Import checks a folder to import (decision 0081) and estimates it for
	// a model: the folder as an absolute path, the files it would send and
	// the cost to show. nil: no import question.
	Import func(path, model string) (folder string, files int, cost string, err error)
	// DefaultRuntime replaces docker as the runtime's default: "native" on
	// Windows x86_64 (decision 0080), "" elsewhere.
	DefaultRuntime string
	// Codex: the codex command answers in the Codex home setup acts on.
	// Without it there is no tools question: setup wires Claude Code, as
	// it always did. ClaudeFound: the claude command answers (the tools
	// question's default). CodexMemories: Codex's own memories are on
	// there (decision 0085 D10).
	Codex, ClaudeFound, CodexMemories bool
	// Vibe: the vibe command answers in the Mistral Vibe home setup acts
	// on (the tools question's found list and default). On Windows the
	// wiring checks Git Bash is discoverable first (phase 3b).
	Vibe bool
	// CodexImport counts the files `backsight import --from codex` would
	// send from Codex's own memories, priced for a model; nil or 0 files:
	// no codex_import question (decision 0085 D10).
	CodexImport func(model string) (files int, cost string)
	// RefreshPrice is what one briefing rewrite costs with a model, and
	// its currency; 0 when no price is known (the option then shows
	// tokens). nil: no cost on the briefing_refresh options.
	RefreshPrice func(model string) (cost float64, currency string)
}

// The briefing refresh floors setup offers (recall.briefing_refresh_interval).
const (
	RefreshFresh    = "1h"
	RefreshBalanced = "6h" // the config default
	RefreshThrifty  = "24h"
)

// One briefing rewrite reads the project's memories. Measured on the
// author's server (2026-11-09 to 2026-11-12, 46 rewrites of 6 pages): about
// 105,000 input and 3,500 output tokens each, over about 6 LLM calls of
// at most 47,000 input tokens (below Haiku 5.5's 100,000-token tier), about 2 rewrites a day per
// active project with the 6 h floor; a replay of the same days put the 1 h
// floor at about 5 and the 24 h floor at 1. The floor caps them at 24 / hours.
const (
	RefreshInputTokens  = 105_000
	RefreshOutputTokens = 3_500
)

// typicalRewrites is the measured rewrites a day per active project of
// each offered floor, in hours.
var typicalRewrites = map[int]int{1: 5, 6: 2, 24: 1}

// refreshCost is a floor's option cost: the rewrites a day of one active
// project, typical and at most, and with a price what they typically cost
// in a month. On a Claude subscription they cost no money but count
// against the plan.
func refreshCost(floorHours int, price float64, currency string, subscription bool) string {
	typical, most := typicalRewrites[floorHours], 24/floorHours
	rewrites := fmt.Sprintf("about %d rewrites a day, %d at most", typical, most)
	if most == 1 {
		rewrites = "1 rewrite a day at most"
	}
	if subscription {
		return fmt.Sprintf("per active project: %s, about %dk input tokens each, counted against your Claude plan", rewrites, RefreshInputTokens/1000)
	}
	if price <= 0 {
		return fmt.Sprintf("per active project: %s, about %dk input tokens each", rewrites, RefreshInputTokens/1000)
	}
	return fmt.Sprintf("about %.2f %s a month per active project (%s)", float64(typical*30)*price, currency, rewrites)
}

// RefreshInterval reads a briefing_refresh answer: a duration of whole
// seconds, 0 or more, in its normal form ("360m" is "6h").
func RefreshInterval(v string) (string, error) {
	var d config.Duration
	if err := d.UnmarshalText([]byte(v)); err != nil {
		return "", err
	}
	if d.Seconds() < 0 {
		return "", fmt.Errorf("%q: 0 (no floor) or more", v)
	}
	return d.String(), nil
}

// The coding tools the tools question picks from.
const (
	ToolsClaude = "claude-code"
	ToolsCodex  = "codex"
	ToolsVibe   = "vibe"
	ToolsBoth   = "both" // legacy alias of claude-code,codex, kept for recorded answers and scripts
)

// Tools reads the tools answer: which of Claude Code, Codex and Mistral
// Vibe setup wires. The answer is a comma-separated list of tool ids in
// any order; the legacy "both" reads as claude-code,codex. No answer is
// Claude Code alone, as before Codex; an id setup does not know counts
// for nothing (Resolve refuses it before this is read).
func Tools(answers map[string]string) (claude, codex, vibe bool) {
	v := answers["tools"]
	if v == "" {
		return true, false, false
	}
	for _, id := range strings.Split(v, ",") {
		switch strings.TrimSpace(id) {
		case ToolsClaude:
			claude = true
		case ToolsCodex:
			codex = true
		case ToolsVibe:
			vibe = true
		case ToolsBoth:
			claude, codex = true, true
		}
	}
	return claude, codex, vibe
}

// ToolsAnswer refuses a tools answer naming an id setup does not know, or
// naming none (a non-empty answer whose canonical form is empty, such as
// ",": silently selecting no tool would install nothing without a word),
// naming the ones it does. "" is no answer (Claude Code alone).
func ToolsAnswer(v string) error {
	if v == "" {
		return nil
	}
	for _, id := range strings.Split(v, ",") {
		switch strings.TrimSpace(id) {
		case ToolsClaude, ToolsCodex, ToolsVibe, ToolsBoth, "":
		default:
			return &UsageError{"tools=" + v + ": setup knows " + ToolsClaude + ", " + ToolsCodex + ", " + ToolsVibe + " (comma-separated for several)"}
		}
	}
	if canonicalToolsAnswer(v) == "" {
		return &UsageError{"tools=" + v + ": name at least one of " + ToolsClaude + ", " + ToolsCodex + ", " + ToolsVibe}
	}
	return nil
}

// canonicalToolsAnswer normalizes a tools answer: the legacy "both" alias
// expanded, ids in the canonical order (claude-code, codex, vibe), no
// duplicates, so it matches the tools question's options however it was
// written. Unknown ids are kept as they are (ToolsAnswer refuses them).
func canonicalToolsAnswer(v string) string {
	var ids []string
	seen := map[string]bool{}
	for _, id := range strings.Split(v, ",") {
		id = strings.TrimSpace(id)
		if id == ToolsBoth {
			for _, alias := range []string{ToolsClaude, ToolsCodex} {
				if !seen[alias] {
					ids, seen[alias] = append(ids, alias), true
				}
			}
			continue
		}
		if id == "" || seen[id] {
			continue
		}
		ids, seen[id] = append(ids, id), true
	}
	order := map[string]int{ToolsClaude: 0, ToolsCodex: 1, ToolsVibe: 2}
	slices.SortStableFunc(ids, func(a, b string) int { return order[a] - order[b] })
	return strings.Join(ids, ",")
}

// Backlog is what a backfill would send: the past sessions of each coding
// tool it covers (ToolsClaude, ToolsCodex, ToolsVibe), in order, and the cost to show
// for them all.
type Backlog struct {
	Tools []ToolSessions
	Cost  string
}

// ToolSessions are a coding tool's past sessions a backfill would send.
type ToolSessions struct {
	Tool     string
	Sessions int
}

// Total is the sessions of every tool.
func (b Backlog) Total() int {
	n := 0
	for _, t := range b.Tools {
		n += t.Sessions
	}
	return n
}

// past says the sessions: as before Codex when the backfill covers
// Claude Code alone, else naming each tool that has some.
func (b Backlog) past() string {
	plural := func(n int) string {
		if n == 1 {
			return "session"
		}
		return "sessions"
	}
	n := b.Total()
	if len(b.Tools) == 1 && b.Tools[0].Tool == ToolsClaude {
		return fmt.Sprintf("%d past %s", n, plural(n))
	}
	label := map[string]string{ToolsClaude: "Claude Code", ToolsCodex: "Codex", ToolsVibe: "Mistral Vibe"}
	var parts, only []string
	for _, t := range b.Tools {
		if t.Sessions > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", t.Sessions, label[t.Tool]))
			only = append(only, label[t.Tool])
		}
	}
	if len(parts) == 1 {
		return fmt.Sprintf("%d past %s %s", n, only[0], plural(n))
	}
	return fmt.Sprintf("%d past sessions (%s)", n, strings.Join(parts, ", "))
}

// Hidden answers have defaults and are never asked.
// role: "server" for a host that only serves the memory (setup --role).
// runtime: "native" for the native runtime (setup --runtime, decision
// 0078); Docker, the default, never appears among the resolved answers,
// so a Docker install's answers and config stay what they always were.
var hidden = map[string]string{"api_port": "8888", "ui_port": "9999", "project": "backsight", "scheduler": "on", "role": config.RoleBoth, "runtime": "docker"}

// known lists every answer id setup accepts.
var known = []string{"provider", "model", "base_url", "ack_subscription", "ack_preview", "tools", "retention", "backups", "briefing_refresh", "reference", "backfill", "import", "import_path", "codex_import", "codex_memories", "consent", "api_port", "ui_port", "project", "scheduler", "role", "runtime"}

// UsageError is an answer setup cannot take; the command exits 2.
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

// Resolve builds the questions that apply and resolves each from in. The
// hidden answers come back in the map.
func Resolve(in Inputs) ([]Question, map[string]string, error) {
	for k := range in.Answers {
		if !slices.Contains(known, k) {
			return nil, nil, &UsageError{fmt.Sprintf("unknown answer %q: setup knows %s", k, strings.Join(known, ", "))}
		}
	}
	if err := ToolsAnswer(in.Answers["tools"]); err != nil {
		return nil, nil, err
	}
	// A tools answer reads the same once canonical — the legacy "both"
	// expanded, ids in the canonical order, no duplicates — so a recorded
	// answer still matches the tools question's options however it was
	// written.
	if v := in.Answers["tools"]; v != "" {
		in.Answers = maps.Clone(in.Answers)
		in.Answers["tools"] = canonicalToolsAnswer(v)
	}
	if v := in.Saved["tools"]; v != "" {
		in.Saved = maps.Clone(in.Saved)
		in.Saved["tools"] = canonicalToolsAnswer(v)
	}
	if v := in.Answers["briefing_refresh"]; v != "" { // "360m" is the "6h" config.toml may hold
		if n, err := RefreshInterval(v); err == nil && n != v {
			in.Answers = maps.Clone(in.Answers)
			in.Answers["briefing_refresh"] = n
		}
	}
	fromConfig := configAnswers(in.Config)
	extra := map[string]string{}
	for k, def := range hidden {
		if k == "runtime" && in.DefaultRuntime != "" {
			def = in.DefaultRuntime
		}
		v := def
		if c, ok := fromConfig[k]; ok {
			if a, given := in.Answers[k]; given && a != c {
				if k == "runtime" { // the memory moves with the runtime: never by an edit
					return nil, nil, &UsageError{fmt.Sprintf("this install's server runs on the %s runtime (answer runtime=%s): backsight server runtime switch %s moves it, its memory with it; or drop the answer", c, a, a)}
				}
				return nil, nil, &UsageError{fmt.Sprintf("config.toml already sets %s to %q (answer %q): edit %s in config.toml, or drop the answer", k, c, a, configKey[k])}
			}
			v = c
		} else if a, ok := in.Answers[k]; ok {
			v = a
		} else if s := in.Saved[k]; s != "" {
			v = s
		}
		if k == "scheduler" {
			if v != "on" && v != "off" {
				return nil, nil, &UsageError{fmt.Sprintf("scheduler=%s: on or off", v)}
			}
		} else if k == "role" {
			if v != config.RoleBoth && v != config.RoleServer {
				return nil, nil, &UsageError{fmt.Sprintf("role=%s: %s or %s", v, config.RoleBoth, config.RoleServer)}
			}
		} else if k == "runtime" {
			if v != "docker" && v != "native" {
				return nil, nil, &UsageError{fmt.Sprintf("runtime=%s: docker or native", v)}
			}
		} else if k == "project" {
			if !projectRE.MatchString(v) {
				return nil, nil, &UsageError{fmt.Sprintf("project=%s: lowercase letters, digits, - and _", v)}
			}
		} else if n, err := strconv.Atoi(v); err != nil || n < 1 || n > 65535 {
			return nil, nil, &UsageError{fmt.Sprintf("%s=%s is not a port", k, v)}
		}
		extra[k] = v
	}
	if extra["api_port"] == extra["ui_port"] {
		return nil, nil, &UsageError{"api_port and ui_port must differ"}
	}
	if extra["runtime"] == "native" && extra["role"] == config.RoleServer {
		return nil, nil, &UsageError{config.NativeServerOnly}
	}
	if extra["runtime"] == "docker" {
		delete(extra, "runtime")
	}
	// A server-only host runs no Claude Code: nothing of it to ask about.
	serverOnly := extra["role"] == config.RoleServer
	// A client extracts nothing and backs nothing up: its [llm] only
	// prices estimates, its provider and model come from config.toml
	// (connect writes the host's), and backups are the host's.
	remote := in.Config != nil && in.Config.Server.Mode == "remote"
	pick := func(q *Question) error {
		ans, given := in.Answers[q.ID]
		if given && ans == "" && q.ID != "base_url" { // empty is no answer (only a base URL may be empty)
			given = false
		}
		if c, ok := fromConfig[q.ID]; ok {
			if given && ans != c {
				return &UsageError{fmt.Sprintf("config.toml already sets %s to %q (answer %q): edit %s in config.toml, or drop the answer", q.ID, c, ans, configKey[q.ID])}
			}
			q.Value, q.Source = c, "config"
			return nil
		}
		switch {
		case given:
			q.Value, q.Source = ans, "answer"
		case in.Saved[q.ID] != "":
			q.Value, q.Source = in.Saved[q.ID], "saved"
		}
		return nil
	}
	var qs []Question
	add := func(q Question) error {
		if err := pick(&q); err != nil {
			return err
		}
		if q.Value != "" && !q.Free && !q.accepts(q.Value) {
			return &UsageError{fmt.Sprintf("%s=%s is not one of %s", q.ID, q.Value, strings.Join(q.values(), ", "))}
		}
		qs = append(qs, q)
		return nil
	}

	pq := Question{ID: "provider", Prompt: "Which LLM should the memory server use to extract facts from your sessions?",
		Free: true, Default: "deepseek", Recommended: "deepseek", Required: true}
	for _, p := range Presets {
		pq.Options = append(pq.Options, Option{Value: p.AnswerID(), Label: p.Label, Cost: p.Cost, Caveat: p.Caveat})
	}
	if err := add(pq); err != nil {
		return nil, nil, err
	}
	provider := qs[0].Value
	if saved := in.Saved["provider"]; saved != "" && saved != orDefault(provider, "deepseek") {
		// The provider changed: the earlier model, URL and acknowledgement
		// belonged to the old one.
		in.Saved = maps.Clone(in.Saved)
		for k := range in.Saved {
			if ProviderChangeInvalidates(k) {
				delete(in.Saved, k)
			}
		}
	}
	preset, listed := PresetFor(provider)
	provider = orDefault(provider, "deepseek")
	if qs[0].Value == "" {
		preset, listed = Presets[0], true
	}

	mq := Question{ID: "model", Prompt: "Which model?", Free: true}
	if listed {
		mq.Default, mq.Recommended = preset.Model, preset.Model
		mq.Options = preset.ModelOptions
		if len(mq.Options) == 0 {
			mq.Options = []Option{{Value: preset.Model, Label: "the " + provider + " preset"}}
		}
	} else {
		mq.Required = true // an unlisted provider has no preset
	}
	if err := add(mq); err != nil {
		return nil, nil, err
	}
	model := orDefault(qs[len(qs)-1].Value, mq.Default)

	baseAsked, baseResolved := false, false
	baseURL := ""
	switch {
	case remote, provider == "deepseek", provider == "claude-code":
	default:
		baseAsked = true
		bq := Question{ID: "base_url", Prompt: "Base URL of the provider's API (empty: the provider's own)", Free: true, Default: preset.BaseURL}
		if provider == "ollama" {
			bq.Prompt = "Ollama's address as the server container sees it. On Linux, Ollama must listen on an address the container reaches (OLLAMA_HOST): backsight guide install#local-models-with-ollama"
		}
		if err := add(bq); err != nil {
			return nil, nil, err
		}
		resolved := qs[len(qs)-1]
		baseURL, baseResolved = resolved.Value, resolved.Source != ""
		if !baseResolved {
			baseURL = resolved.Default
		}
	}
	nativeProvider, nativeModel, nativeBase := NormalizeProvider(provider, model, baseURL)
	if !baseAsked || baseResolved && baseURL == "" {
		nativeBase = ""
	}
	if provider == "claude-code" {
		if err := add(SubscriptionQuestion(remote)); err != nil {
			return nil, nil, err
		}
	}
	previewModel := config.IsMistral5Model(model)
	if previewModel {
		if in.Saved["ack_preview"] == "yes" {
			recorded := in.PreviewConsent
			hostID, serverID, epoch := "", "", in.ConsentEpoch
			if recorded != nil {
				hostID, serverID = recorded.HostID, recorded.ServerID
				if epoch == "" {
					epoch = recorded.ConsentEpoch
				}
			}
			desired := NewPreviewScope(nativeProvider, nativeModel, nativeBase, hostID, serverID, epoch)
			if remote && recorded != nil { // the terms and no endpoint came with the host's token
				desired = *recorded
				desired.Provider, desired.Model = nativeProvider, nativeModel
			}
			if recorded == nil || !recorded.Acknowledged || !recorded.SameScope(desired) {
				in.Saved = maps.Clone(in.Saved)
				delete(in.Saved, "ack_preview")
			}
		}
		if err := add(PreviewQuestion(remote)); err != nil {
			return nil, nil, err
		}
	}

	// Which coding tools to wire, asked when Codex or Mistral Vibe is
	// there: without either, setup wires Claude Code as it always did.
	// The default is every tool found; the options offer each found tool
	// alone, each found pair, and all found. On Windows, Vibe is offered
	// when detectVibe found it; the wiring itself (client install --vibe)
	// checks Git Bash is discoverable first (0104 D2, phase 3b).
	claude, codex, vibe := !serverOnly, false, false
	if (in.Codex || in.Vibe) && !serverOnly {
		found := []string{}
		if in.ClaudeFound {
			found = append(found, ToolsClaude)
		}
		if in.Codex {
			found = append(found, ToolsCodex)
		}
		if in.Vibe {
			found = append(found, ToolsVibe)
		}
		label := map[string]string{ToolsClaude: "Claude Code", ToolsCodex: "Codex", ToolsVibe: "Mistral Vibe"}
		var options []Option
		for _, id := range found {
			options = append(options, Option{Value: id, Label: label[id]})
		}
		for i, a := range found {
			for _, b := range found[i+1:] {
				options = append(options, Option{Value: a + "," + b, Label: label[a] + " and " + label[b]})
			}
		}
		if len(found) > 2 {
			options = append(options, Option{Value: strings.Join(found, ","), Label: "all found tools"})
		}
		def := strings.Join(found, ",")
		tq := Question{ID: "tools", Prompt: "Which coding tools should backsight wire? They share one memory.", Default: def, Recommended: def, Options: options}
		if err := add(tq); err != nil {
			return nil, nil, err
		}
		claude, codex, vibe = Tools(map[string]string{"tools": orDefault(qs[len(qs)-1].Value, tq.Default)})
	} else if _, wantsCodex, wantsVibe := Tools(in.Answers); (wantsCodex && !in.Codex || wantsVibe && !in.Vibe) && !serverOnly {
		missing := ToolsCodex
		if wantsVibe && !in.Vibe {
			missing = ToolsVibe
		}
		return nil, nil, &UsageError{"tools=" + in.Answers["tools"] + ": the " + missing + " command was not found (install it, or answer tools=" + ToolsClaude + ")"}
	}

	if claude {
		rq := Question{ID: "retention", Prompt: "How long should Claude Code keep its transcripts? Backfill and memory rebuilds read them.",
			Free: true, Default: RecommendedRetention, Recommended: RecommendedRetention,
			Options: []Option{{Value: RecommendedRetention, Label: "ten years"}, {Value: "keep", Label: "leave Claude Code's setting as it is", Caveat: "Claude Code deletes transcripts after 30 days by default"}}}
		if err := add(rq); err != nil {
			return nil, nil, err
		}
		if v := qs[len(qs)-1].Value; v != "" && v != "keep" {
			if n, err := strconv.Atoi(v); err != nil || n < 1 {
				return nil, nil, &UsageError{fmt.Sprintf("retention=%s: a number of days ≥ 1, or keep", v)}
			}
		}
	}

	if !remote { // a client's backups are its host's
		if err := add(Question{ID: "backups", Prompt: "Back up the memory every day (encrypted, 7 daily + 4 weekly kept)?", Default: "on", Recommended: "on",
			Options: []Option{{Value: "on", Label: "daily encrypted backups"}, {Value: "off", Label: "no backups", Caveat: "a lost disk loses the memory"}}}); err != nil {
			return nil, nil, err
		}
	}
	// How often the server may rewrite a briefing page: a server-only
	// host shows no briefing and keeps the default its clients have.
	if !serverOnly {
		var price float64
		var currency string
		sub := provider == "claude-code"
		if in.RefreshPrice != nil && !sub {
			price, currency = in.RefreshPrice(model)
		}
		rq := Question{ID: "briefing_refresh", Prompt: "How often may the memory server rewrite a project's briefing, the summary each session starts with? " +
			"Each rewrite reads the project's memories with the server's LLM. Every PC sharing this memory should use the same value.",
			Free: true, Default: RefreshBalanced, Recommended: RefreshBalanced,
			Options: []Option{
				{Value: RefreshFresh, Label: "every hour at most: the briefing follows your latest work closely", Cost: refreshCost(1, price, currency, sub)},
				{Value: RefreshBalanced, Label: "every 6 hours at most: balanced", Cost: refreshCost(6, price, currency, sub)},
				{Value: RefreshThrifty, Label: "once a day at most: the cheapest", Cost: refreshCost(24, price, currency, sub), Caveat: "a session can start on a briefing up to a day behind; memory_search still finds the newest memories"},
			}}
		if err := pick(&rq); err != nil {
			return nil, nil, err
		}
		if rq.Value != "" {
			v, err := RefreshInterval(rq.Value)
			if err != nil {
				return nil, nil, &UsageError{fmt.Sprintf("briefing_refresh=%s: %v", rq.Value, err)}
			}
			rq.Value = v
		}
		qs = append(qs, rq)
	}
	if in.ReferencePieces > 0 && claude {
		if err := add(Question{ID: "reference", Prompt: fmt.Sprintf("%d pieces of an older Hindsight install are wired into Claude Code. Retire them once backsight is installed (undoable; the old server is left untouched)?", in.ReferencePieces),
			Default: "retire", Recommended: "retire",
			Options: []Option{{Value: "retire", Label: "retire them (backup copies kept, setup --undo restores them)"}, {Value: "keep", Label: "leave them", Caveat: "both memories then inject into every prompt"}}}); err != nil {
			return nil, nil, err
		}
	}
	if in.Backfill != nil && (claude || codex || vibe) {
		if b := in.Backfill(model, claude, codex, vibe); b.Total() > 0 {
			bq := Question{ID: "backfill", Prompt: "Send your " + b.past() + " to the memory, in the background?", Default: "yes", Recommended: "yes",
				Options: []Option{{Value: "yes", Label: "backfill in the background (jobs tick), within a spending cap", Cost: b.Cost}, {Value: "no", Label: "start empty"}}}
			if provider == "claude-code" {
				bq.Default, bq.Recommended = "no", "no"
				bq.Options[0].Caveat = "months of sessions replayed unattended on your subscription"
			}
			if previewModel {
				bq.Default, bq.Recommended = "no", "no"
				bq.Options[0].Caveat = "unattended Public Preview extraction: possible training use, no data-collection opt-out or ZDR; this historical send is separate from ack_preview"
			}
			if err := add(bq); err != nil {
				return nil, nil, err
			}
		}
	}
	if in.Import != nil && !serverOnly {
		iq := Question{ID: "import", Prompt: "Import memory files from another tool or a notes folder (Markdown and text files), in the background?", Default: "no", Recommended: "no",
			Options: []Option{{Value: "no", Label: "no import"}, {Value: "yes", Label: "import a folder (asks which one)"}}}
		if provider == "claude-code" {
			iq.Options[1].Caveat = "a whole folder sent unattended on your subscription"
		}
		if previewModel {
			iq.Default, iq.Recommended = "no", "no"
			iq.Options[1].Caveat = "a whole folder sent unattended with Public Preview extraction: possible training use, no data-collection opt-out or ZDR; separate from ack_preview"
		}
		if err := add(iq); err != nil {
			return nil, nil, err
		}
		if qs[len(qs)-1].Value == "yes" {
			pq := Question{ID: "import_path", Prompt: "Folder to import (its subfolders too; backsight import <folder> --plan previews it)", Free: true, Required: true}
			if err := pick(&pq); err != nil {
				return nil, nil, err
			}
			// Only this run's answer is checked: a saved folder deleted since
			// must not stop every later setup (the import step reports it).
			if pq.Value != "" && pq.Source == "answer" {
				folder, n, cost, err := in.Import(pq.Value, model)
				if err != nil {
					return nil, nil, &UsageError{fmt.Sprintf("import_path=%s: %v (answer import=no to skip the import)", pq.Value, err)}
				}
				pq.Value = folder
				files := "files"
				if n == 1 {
					files = "file"
				}
				pq.Options = []Option{{Value: pq.Value, Label: fmt.Sprintf("%d %s to import, within a spending cap", n, files), Cost: cost}}
				if previewModel {
					pq.Options[0].Caveat = "Public Preview extraction: possible training use, no data-collection opt-out or ZDR; this historical import is separate from ack_preview"
				}
			}
			qs = append(qs, pq)
		}
	}
	// Codex's own memories, imported as answered, before the step that
	// may turn them off.
	if codex && !serverOnly && in.CodexImport != nil {
		if n, cost := in.CodexImport(model); n > 0 {
			files := "files"
			if n == 1 {
				files = "file"
			}
			cq := Question{ID: "codex_import", Prompt: fmt.Sprintf("Codex's own memories hold %d %s backsight can import (their summaries, each to its project). Import them in the background?", n, files),
				Default: "no", Recommended: "yes",
				Options: []Option{{Value: "yes", Label: fmt.Sprintf("import %d %s, within a spending cap (backsight import --from codex)", n, files), Cost: cost},
					{Value: "no", Label: "leave them in Codex"}}}
			if provider == "claude-code" {
				cq.Options[0].Caveat = "sent unattended on your subscription"
			}
			if previewModel {
				cq.Default, cq.Recommended = "no", "no"
				cq.Options[0].Caveat = "sent unattended with Public Preview extraction: possible training use, no data-collection opt-out or ZDR; separate from ack_preview"
			}
			if err := add(cq); err != nil {
				return nil, nil, err
			}
		}
	}
	// Codex's own memories, turned off only as answered (the step comes
	// after the imports, so their files can be imported first).
	if codex && in.CodexMemories {
		if err := add(Question{ID: "codex_memories", Prompt: "Codex's own memories are on. Beside backsight's, two memories would answer the same questions. Turn Codex's off (undoable)?",
			Default: "off", Recommended: "off",
			Options: []Option{{Value: "off", Label: "turn them off in Codex's config.toml (a copy kept; setup --undo and uninstall turn them on again)"},
				{Value: "keep", Label: "keep them on", Caveat: "both memories then add their context to every Codex session"}}}); err != nil {
			return nil, nil, err
		}
	}
	if err := add(Question{ID: "consent", Prompt: "Go ahead with this plan?", Required: true,
		Options: []Option{{Value: "yes", Label: "set up backsight"}, {Value: "no", Label: "stop here, change nothing"}}}); err != nil {
		return nil, nil, err
	}

	return qs, extra, nil
}

// Defaults fills every unanswered question that has a default and is not
// Required (--non-interactive), and returns the ids still unanswered.
func Defaults(qs []Question) (missing []string) {
	for i := range qs {
		q := &qs[i]
		if !q.Asked() {
			continue
		}
		if q.Default != "" && !q.Required {
			q.Value, q.Source = q.Default, "default"
			continue
		}
		if q.ID == "base_url" { // empty is a valid base URL: the provider's own
			q.Source = "default"
			continue
		}
		missing = append(missing, q.ID)
	}
	return missing
}

// Values maps each question to its resolved value.
func Values(qs []Question) map[string]string {
	out := map[string]string{}
	for _, q := range qs {
		if q.Value != "" {
			out[q.ID] = q.Value
		}
	}
	return out
}

func (q Question) accepts(v string) bool { return slices.Contains(q.values(), v) }

func (q Question) values() []string {
	out := make([]string, 0, len(q.Options))
	for _, o := range q.Options {
		out = append(out, o.Value)
	}
	return out
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// configKey names the config.toml key behind an answer.
var configKey = map[string]string{"provider": "llm.provider", "model": "llm.model", "base_url": "llm.base_url",
	"retention": config.RetentionKey, "backups": "backup.enabled", "briefing_refresh": "recall.briefing_refresh_interval", "api_port": "server.url", "ui_port": "server.ui_port", "project": "server.project", "role": "server.role", "runtime": "server.runtime"}

// configAnswers are the answers an existing config already gives.
func configAnswers(c *config.Config) map[string]string {
	out := map[string]string{}
	if c == nil {
		return out
	}
	answerID, _ := IdentityForConfig(c.LLM)
	out["provider"], out["model"] = answerID, c.LLM.Model
	if answerID != "deepseek" && answerID != "claude-code" {
		out["base_url"] = c.LLM.BaseURL
	}
	if c.Clients.ClaudeCode.RetentionDays > 0 { // 0: not managed yet, still a question
		out["retention"] = strconv.Itoa(c.Clients.ClaudeCode.RetentionDays)
	}
	out["backups"] = map[bool]string{true: "on", false: "off"}[c.Backup.Enabled]
	out["briefing_refresh"] = c.Recall.BriefingRefreshInterval.String()
	if p, err := c.APIPort(); err == nil {
		out["api_port"] = strconv.Itoa(p)
	}
	out["ui_port"] = strconv.Itoa(c.Server.UIPort)
	out["project"] = c.Server.Project
	out["role"] = c.Server.Role
	out["runtime"] = c.RuntimeKind()
	for k, v := range out {
		if v == "" && k != "base_url" {
			delete(out, k)
		}
	}
	return out
}

var projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// Keys returns the sorted ids of m.
func Keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
