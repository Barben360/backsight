package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"sort"
	"strings"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
)

// Bank profile and the config keys backsight owns on it (decision 0049).
// Each owned key is replaced whole (a user's extra strategy or label under
// retain_strategies or entity_labels does not survive a send); every other
// key on the bank is left as it is.
const (
	bankName    = "backsight memory"
	bankMission = "Write every fact in English. Long-term memory of one developer's work with Claude Code across projects: " +
		"decisions and their reasons, corrections, conventions, pitfalls and fixes, decided plans, and delivered outcomes git and GitHub cannot show."
)

// rules: no process steps (commits, pushes, branches, CI, PRs opened):
// the conversation and git hold them, and each costs extraction and
// consolidation (decision 0083 C6). A delivered outcome is kept only when
// git and GitHub cannot answer it, a statement of behaviour is a
// convention or a decision, and a decided plan is kind plan (decision
// 0096 §8, amending C6: 60 % of sampled state-only observations were
// lines git or GitHub hold, and plans came out as conventions or
// decisions). The import strategy shares them: its own rule already says
// a log line or a status holds no fact.
// A plan never becomes a delivered state (issue 317: a note "the agent
// deploys X for plan 8" came out as "X was deployed and verified").
const rules = `Write every fact in English, whatever the language of the source. Keep identifiers, file paths, commands, versions, URLs, issue and pull request numbers, and quoted user wording exactly as written.
Extract only durable knowledge a coding agent will need in later sessions: decisions with their reasons, corrections of earlier facts, conventions and preferences, pitfalls with their cause and fix, lessons, plans the developer decided, and delivered outcomes git and GitHub cannot show.
Keep a delivered outcome only when git and GitHub cannot answer it: where something was deployed or installed, a setting changed outside the repository, an external account or service. A pull request merged or a release published is not kept on its own; an outcome that settles a kept plan or open item is kept, in one sentence naming it.
A statement of how something behaves is a convention or a decision, never a state.
Do not extract process steps: commits made, pushes, branches created or deleted, rebases, CI runs and their status, pull requests opened or updated, waiting states.
Do not extract hypotheses, guesses, intermediate debugging steps, abandoned approaches, or anything the source later contradicts; keep only the final outcome.
A plan, a pending step or an intended change the developer decided is a plan: keep it with its date and what settles it, never as a convention, a decision or a state. An assignment or an intended step is never a delivered outcome: only a source that says something was done, verified, merged or released yields a state.
One fact per statement, self-contained: name the project, component or tool it is about.
Use absolute dates (YYYY-MM-DD) taken from the source timestamps, never relative ones such as yesterday or last week.
Never record secrets, tokens, passwords or keys, even partially.
Label each fact with its kind.`

// conversationRules: a permission or restriction given for one task is
// not a standing rule (issue 317: "merge it yourself" for one PR became
// "the agent merges once CI passes").
const conversationRules = rules + `
The source is a coding session between a developer and an AI coding agent: what the developer asked, approved or corrected carries more weight than what the agent proposed.
A permission or restriction granted for one task is recorded with that scope ("for the CI speedup pull request").`

const documentRules = rules + `
The source is a note someone chose to store: keep every durable statement in it, with its reason. A note that states a plan keeps it a plan.`

// subagentRules: a report is not a note someone chose to keep, and a bare
// status ("monitoring CI") is no fact (decision 0071 C5, E30 V5). The
// constraints of its brief are the task's, not the developer's rules
// (issue 317: "merging is left to the developer" in a hand-back became a
// user convention).
const subagentRules = rules + `
The source is the final report of a sub-agent. A report that only says work is in progress, being monitored or waiting, with no finding, cause, decision or delivered result, holds no fact. Keep findings with their cause, decisions with their reason, and what was delivered and where.
Constraints the sub-agent was given for its task (do not merge, do not push) are not the developer's rules: never extract them as conventions or attribute them to the user.`

// importRules: a whole folder holds logs, statuses and drafts beside the
// notes worth keeping, so imported files get a stricter rule than a note
// someone chose to store.
const importRules = rules + `
The source is a file imported from another memory or notes tool. Keep durable statements (decisions, conventions, pitfalls, facts about people, projects and tools) with their reason. A log line, a status, a to-do or a draft without a conclusion holds no fact.`

// kindValues are the kind label's values (decision 0096 §8 narrowed state
// and added plan, a volatile kind like state; memory_store does not offer
// plan: sessions hold plans, agents store durable facts).
var kindValues = [][2]string{
	{"decision", "A choice that was made, with its reason."},
	{"correction", "A fact that replaces or invalidates an earlier one."},
	{"convention", "A rule, preference or standard to follow."},
	{"pitfall", "Something that broke or misled, with its cause and fix."},
	{"state", "A delivered outcome git and GitHub cannot show (deployed where, a setting changed outside the repository, an external service), as of its date."},
	{"lesson", "A generalised insight to reuse elsewhere."},
	{"plan", "A plan, pending step or intended change, with its date and what settles it."},
}

// zoneKey is the bank's zone: the one the server shows memory times in
// when it consolidates, reflects and lists observations (Hindsight 1.3.0
// on), whatever offset a retain item carried; its stored times keep none.
const zoneKey = "default_timezone"

// bankTemplate is the config backsight sets on the bank; zone, the
// user's server.timezone, adds the bank's zone when set (decision 0096
// §10: never guessed from the host, since PCs in other zones share it).
func bankTemplate(zone string) map[string]any {
	values := make([]map[string]string, len(kindValues))
	for i, v := range kindValues {
		values[i] = map[string]string{"value": v[0], "description": v[1]}
	}
	strategy := func(instructions string) map[string]any {
		return map[string]any{"retain_extraction_mode": "custom", "retain_custom_instructions": instructions, "retain_chunk_size": 30000}
	}
	tmpl := map[string]any{
		"retain_mission":          bankMission,
		"retain_default_strategy": "conversation",
		"retain_strategies": map[string]any{"conversation": strategy(conversationRules), "document": strategy(documentRules),
			"subagent": strategy(subagentRules), "import": strategy(importRules)},
		"entity_labels": []map[string]any{{"key": "kind", "tag": true, "type": "multi-values", "optional": true,
			"description": "What kind of knowledge the fact is.", "values": values}},
		"entities_allow_free_form": true,
		"enable_observations":      true,
		// The mission outranks the server's "one subject and one facet"
		// rule, under which each facet of a fact became its own observation
		// (1.37 observations per fact on the author's install, 1.9 on the
		// replay): one per subject instead, changes dated in it, snapshots
		// rewritten (decision 0096 §8, issue 394). It names two fields of
		// the consolidation answer of the pinned Hindsight (a fact's `new`
		// sentences, an observation it `changes`): in plain words alone it
		// cut the split by a quarter, with the field names by two thirds.
		// Re-check it with scripts/replay-bank-texts.sh on a pin bump.
		"observations_mission": "Write every observation in English. " +
			"Keep one observation per subject in each project (a subject is one component, command, setting, rule, issue or plan), holding its current value, the date it took it and the value it replaced (\"X is Y since <date>; was Z\"). " +
			"The facets of a subject (its value, its reason, its date, where it applies) stay together in its one observation: never split a fact into one observation per facet or per sentence. " +
			"A new detail on a subject goes into that subject's observation, rewritten to hold it, never into a new observation beside it. " +
			"This overrides the rule of one facet per observation: a fact's `new` holds one sentence per subject, with every facet the fact states about it, never one sentence per facet; a new detail on a subject that already has an observation is a `changes` of that observation, whose `text` keeps what it said and adds the detail. " +
			"A snapshot (a count, a list of open items, a version behind) is rewritten, never added beside the older one. " +
			"Consolidate durable knowledge: decisions with their reasons, conventions, pitfalls and fixes, and delivered outcomes git and GitHub cannot show. " +
			"A fact with no date of its own is not a change: never write \"since <date>\" from the date it was mentioned. " +
			"A plan stays a plan, with its date and what settles it. " +
			"A rule the developer stated outranks one inferred from an agent's report.",
		"default_observation_scopes": [][]string{{"project:*"}},
	}
	if zone != "" {
		tmpl[zoneKey] = zone
	}
	return tmpl
}

// TemplateHash identifies the template this binary applies with
// server.timezone zone, bank profile included. Without a zone it is the
// hash builds before the key recorded.
func TemplateHash(zone string) string { return Current(zone).Hash() }

// Template is a bank template as backsight sends it: the bank's profile
// and the config keys it owns. Applied records the one last sent, so a
// later binary can tell its own older template from a change made on the
// server (M5 review rules, "Bank template follows the binary").
type Template struct {
	Name    string         `json:"name"`
	Mission string         `json:"mission"`
	Config  map[string]any `json:"config"`
}

// Current is the template this binary applies with server.timezone zone.
func Current(zone string) Template {
	return Template{Name: bankName, Mission: bankMission, Config: bankTemplate(zone)}
}

// Zone is the bank's zone t sets, "" none.
func (t Template) Zone() string {
	z, _ := t.Config[zoneKey].(string)
	return z
}

// Hash identifies t; a template read back from its record hashes the same
// as when it was sent (JSON keys sorted, numbers kept as written).
func (t Template) Hash() string {
	raw, _ := json.Marshal(map[string]any{"config": t.Config, "name": t.Name, "mission": t.Mission})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SaveApplied records this binary's template with zone at path (0600), as
// the one the bank was given.
func SaveApplied(path, zone string) error {
	raw, err := json.MarshalIndent(Current(zone), "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(raw, '\n'), 0o600)
}

// LoadApplied reads the template SaveApplied recorded; its Hash says which
// one it is.
func LoadApplied(path string) (Template, error) {
	var t Template
	raw, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return t, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// BankResult says what ApplyBank did.
type BankResult struct {
	Bank    string `json:"bank"`
	Created bool   `json:"created"`
	Sent    bool   `json:"sent"`
	Hash    string `json:"template_hash"`
	// Renamed: the legacy bank renamed first (bank rename), as "old → new";
	// RenameWarning: why it was not, the template then going to the old.
	Renamed       string `json:"renamed,omitempty"`
	RenameWarning string `json:"rename_warning,omitempty"`
}

// Zone is the bank's zone as backsight sets it: Name, server.timezone (""
// not set); Was, the zone of the template last applied (its record), which
// a template without one clears. A zone backsight never set (one set on
// the server by hand) is left as it is.
type Zone struct {
	Name, Was string
}

// ApplyBank creates bank if missing and sets backsight's keys on it, unless
// appliedHash says this template is already there (force re-sends).
func ApplyBank(ctx context.Context, c *hindsight.Client, bank, appliedHash string, force bool, zone Zone) (BankResult, error) {
	res := BankResult{Bank: bank, Hash: TemplateHash(zone.Name)}
	banks, err := c.Banks(ctx)
	if err != nil {
		return res, err
	}
	exists := false
	for _, b := range banks {
		exists = exists || b.ID == bank
	}
	if exists && !force && appliedHash == res.Hash {
		return res, nil
	}
	// PUT creates the bank or refreshes its profile (name, mission).
	if err := c.CreateBank(ctx, bank, bankName, bankMission); err != nil {
		return res, err
	}
	res.Created = !exists
	tmpl := bankTemplate(zone.Name)
	patch := maps.Clone(tmpl)
	if zone.Name == "" && zone.Was != "" {
		patch[zoneKey] = nil // JSON null: the server's default again
	}
	if err := c.PatchBankConfig(ctx, bank, patch); err != nil {
		return res, err
	}
	res.Sent = true
	over, err := c.BankConfigOverrides(ctx, bank)
	if err != nil {
		return res, err
	}
	var missing []string
	for k := range tmpl {
		if _, ok := over[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return res, fmt.Errorf("bank %s did not keep %s: check the server's bank config API (HINDSIGHT_API_ENABLE_BANK_CONFIG_API)", bank, strings.Join(missing, ", "))
	}
	return res, nil
}

// BankDrift lists the template keys (with server.timezone zone) bank no
// longer holds as backsight set them (a hand edit in the UI, a server reset). A key matches when every
// value the template sets is there: the server may add its own defaults.
func BankDrift(ctx context.Context, c *hindsight.Client, bank, zone string) ([]string, error) {
	return DriftFrom(ctx, c, bank, bankTemplate(zone))
}

// DriftFrom is BankDrift against another template's config keys (an
// older one, from its record).
func DriftFrom(ctx context.Context, c *hindsight.Client, bank string, tmpl map[string]any) ([]string, error) {
	over, err := c.BankConfigOverrides(ctx, bank)
	if err != nil {
		return nil, err
	}
	var drift []string
	for k, want := range tmpl {
		raw, ok := over[k]
		var got any
		if !ok || json.Unmarshal(raw, &got) != nil || !holds(normal(want), got) {
			drift = append(drift, k)
		}
	}
	sort.Strings(drift)
	return drift, nil
}

// normal gives v the shape JSON decoding gives (maps, []any, float64).
func normal(v any) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

// holds reports whether got has every value of want; objects may carry
// more keys, lists must match item by item.
func holds(want, got any) bool {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range w {
			if !holds(v, g[k]) {
				return false
			}
		}
		return true
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for i := range w {
			if !holds(w[i], g[i]) {
				return false
			}
		}
		return true
	default:
		return want == got
	}
}
