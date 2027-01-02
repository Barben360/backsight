package setup

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
)

// Record is <state>/setup.json: the last setup run, what --resume reuses
// and what --undo reverses (decision 0064). It never holds a secret.
type Record struct {
	SchemaVersion int               `json:"schema_version"`
	Run           string            `json:"run"`
	StartedAt     time.Time         `json:"started_at"`
	Profile       string            `json:"profile,omitempty"` // CLAUDE_CONFIG_DIR given to setup
	Answers       map[string]string `json:"answers"`
	Steps         []Step            `json:"steps"`
	Undo          Undo              `json:"undo"`
	// ConfigSHA: the hash of the config.toml setup wrote; while it matches,
	// the file is setup's own and its answers can still change (0064).
	ConfigSHA string `json:"config_sha,omitempty"`
	Finished  bool   `json:"finished"`
	// LLMKey records only the non-secret scope of the last confirmed provider
	// key, never the key or a fingerprint of it.
	LLMKey *LLMKeyConfirmation `json:"llm_key,omitempty"`
	// PreviewConsents records acknowledged Public Preview scopes by stable
	// host id (local) or server id (remote client). It never holds a key.
	PreviewConsents map[string]consent.Record `json:"preview_consents,omitempty"`
	// ConsentRotationID hands the current setup run's write-ahead journal to
	// its server step. It is a random non-secret id, never key material.
	ConsentRotationID string `json:"consent_rotation_id,omitempty"`

	// extra holds fields this binary does not know, saved back unchanged.
	extra map[string]json.RawMessage
}

// LLMKeyConfirmation is the provider-key scope a user confirmed with secret set.
type LLMKeyConfirmation struct {
	ScopeSHA256 string `json:"scope_sha256"`
	Confirmed   bool   `json:"confirmed"`
}

type plain Record // Record without its JSON methods

func (r *Record) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*plain)(r)); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for _, k := range recordKnownKeys() {
		delete(all, k)
	}
	r.extra = nil
	if len(all) > 0 {
		r.extra = all
	}
	return nil
}

func (r Record) MarshalJSON() ([]byte, error) {
	known, err := json.Marshal(plain(r))
	if err != nil || len(r.extra) == 0 {
		return known, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(known, &all); err != nil {
		return nil, err
	}
	for k, v := range r.extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}

func recordKnownKeys() []string {
	t := reflect.TypeOf(plain{})
	keys := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// PreserveUnknown carries fields this binary does not know into a new run's
// record, so replacing the previous run cannot silently discard newer state.
func (r *Record) PreserveUnknown(from *Record) {
	r.extra = nil
	if from == nil {
		return
	}
	for k, v := range from.extra {
		if r.extra == nil {
			r.extra = map[string]json.RawMessage{}
		}
		r.extra[k] = append(json.RawMessage(nil), v...)
	}
}

// Step is one step's outcome.
type Step struct {
	Name   string    `json:"name"`
	Status string    `json:"status"` // done | skipped | failed | planned
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// Undo is what setup changed that it may change back.
type Undo struct {
	// ConfigRuns are the config-editor runs setup made (pre-images), in order.
	ConfigRuns []string `json:"config_runs,omitempty"`
	// CreatedConfig: setup wrote config.toml (undo keeps it, decision 0064).
	CreatedConfig bool `json:"created_config,omitempty"`
	// ClientProfiles: the Claude Code profiles (absolute) where setup
	// installed the plugin, which was not there before.
	ClientProfiles []string `json:"client_profiles,omitempty"`
	// CodexHomes: the Codex homes (absolute) where setup added backsight's
	// plugins, which were not there before.
	CodexHomes []string `json:"codex_homes,omitempty"`
	// VibeHomes: the Mistral Vibe homes (absolute) where setup added
	// backsight's plugin, which was not there before.
	VibeHomes []string `json:"vibe_homes,omitempty"`
	// Scheduler: the scheduler entries were not installed before setup.
	Scheduler bool `json:"scheduler,omitempty"`
	// ServerStarted: the server was not answering before setup.
	ServerStarted bool `json:"server_started,omitempty"`
	// Timers: reference systemd user timers setup stopped (§11.5).
	Timers []string `json:"timers,omitempty"`
	// Retention: per client retention run, the cleanupPeriodDays it wrote
	// (JSON). Undo puts the old value back only over that one.
	Retention map[string]string `json:"retention,omitempty"`
}

// Empty reports whether there is nothing to undo.
func (u Undo) Empty() bool {
	return len(u.ConfigRuns) == 0 && len(u.ClientProfiles) == 0 && len(u.CodexHomes) == 0 && len(u.VibeHomes) == 0 && !u.Scheduler && !u.ServerStarted && len(u.Timers) == 0
}

// RecordVersion of setup.json.
const RecordVersion = 1

// LLMKeyScope hashes a length-prefixed setup answer id and the normalized
// endpoint host. The input is decimal byte length, ':', answer id, then host;
// model and key material are deliberately absent.
func LLMKeyScope(answerID, baseURL string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:", len(answerID))
	_, _ = h.Write([]byte(answerID))
	_, _ = h.Write([]byte(baseURLHost(baseURL)))
	return fmt.Sprintf("%x", h.Sum(nil))
}

// LLMKeyConfirmed reports whether r holds an explicit confirmation for this
// exact scope. A nil record, a legacy record or a different scope is unconfirmed.
func (r *Record) LLMKeyConfirmed(answerID, baseURL string) bool {
	return r != nil && r.LLMKey != nil && r.LLMKey.Confirmed && r.LLMKey.ScopeSHA256 == LLMKeyScope(answerID, baseURL)
}

// ConfirmLLMKey records confirmation of the current non-secret key scope.
func (r *Record) ConfirmLLMKey(answerID, baseURL string) {
	if r.LLMKey == nil {
		r.LLMKey = &LLMKeyConfirmation{}
	}
	r.LLMKey.ScopeSHA256 = LLMKeyScope(answerID, baseURL)
	r.LLMKey.Confirmed = true
}

// NewPreviewScope builds the current non-secret Preview scope from a native
// LLM triple. Only the normalized endpoint host is recorded, never its URL.
func NewPreviewScope(nativeProvider, model, baseURL, hostID, serverID, epoch string) consent.Record {
	return consent.Record{HostID: hostID, ServerID: serverID, Provider: nativeProvider, Model: model,
		EndpointHost: baseURLHost(baseURL), TermsVersion: consent.PreviewTermsVersion,
		Kind: consent.PreviewKind, NoticeURL: consent.PreviewNoticeURL, ConsentEpoch: epoch}
}

// PreviewConsentConfirmed reports whether key holds an acknowledged record
// for exactly scope. A missing, legacy or different scope is unconfirmed.
func (r *Record) PreviewConsentConfirmed(key string, scope consent.Record) bool {
	if r == nil {
		return false
	}
	recorded, ok := r.PreviewConsents[key]
	return ok && recorded.Acknowledged && recorded.SameScope(scope)
}

// ConfirmPreviewConsent records an accepted scope under key. Other hosts and
// servers keep their own entries.
func (r *Record) ConfirmPreviewConsent(key string, scope consent.Record) {
	if r.PreviewConsents == nil {
		r.PreviewConsents = map[string]consent.Record{}
	}
	scope.Acknowledged = true
	r.PreviewConsents[key] = scope
}

// ClientPreviewScope is the scope this PC accepted for the server serverID it
// joined, as its config names the host's provider and model today. The token
// gives a client the host's epoch and terms, and no endpoint: a change of
// either comes with another epoch, and a key this PC does not have. confirmed
// is false without an exact acknowledged record.
func (r *Record) ClientPreviewScope(serverID, provider, model string) (scope consent.Record, confirmed bool) {
	if r == nil || serverID == "" {
		return consent.Record{ServerID: serverID, Provider: provider, Model: model}, false
	}
	recorded := r.PreviewConsents[serverID]
	scope = recorded
	scope.HostID, scope.ServerID, scope.Provider, scope.Model, scope.EndpointHost = "", serverID, provider, model, ""
	return scope, recorded.Acknowledged && recorded.ConsentEpoch != "" && recorded.SameScope(scope)
}

// Load reads path; a missing file is (nil, nil).
func Load(path string) (*Record, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if r.SchemaVersion > RecordVersion {
		return nil, fmt.Errorf("%s was written by a newer backsight", path)
	}
	return &r, nil
}

// Save writes r atomically.
func (r *Record) Save(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.MkdirPrivate(filepath.Dir(path)); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(b, '\n'), 0o600)
}

// Done reports whether step name finished in this run.
func (r *Record) Done(name string) bool {
	for _, s := range r.Steps {
		if s.Name == name && (s.Status == "done" || s.Status == "skipped") {
			return true
		}
	}
	return false
}

// Set records step s, replacing an earlier outcome of the same step.
func (r *Record) Set(s Step) {
	for i := range r.Steps {
		if r.Steps[i].Name == s.Name {
			r.Steps[i] = s
			return
		}
	}
	r.Steps = append(r.Steps, s)
}

// AddRuns appends config-editor runs not recorded yet.
func (u *Undo) AddRuns(runs ...string) {
	for _, r := range runs {
		seen := false
		for _, have := range u.ConfigRuns {
			seen = seen || have == r
		}
		if !seen && r != "" {
			u.ConfigRuns = append(u.ConfigRuns, r)
		}
	}
}
