// Package state holds backsight's runtime state: state.json and locks
// (SPEC Appendix A.3, §11.4).
package state

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/paths"
)

// SchemaVersion of state.json this binary reads and writes.
const SchemaVersion = 1

type State struct {
	SchemaVersion           int       `json:"schema_version"`
	AppliedMigrations       []string  `json:"applied_migrations"`
	BankConfigHash          string    `json:"bank_config_hash"`
	PluginVersion           string    `json:"plugin_version"`
	ShimTarget              string    `json:"shim_target"`
	Backfill                *Backfill `json:"backfill"`
	ReplacedFrom            string    `json:"replaced_from"`
	FirstSessionNoticeShown bool      `json:"first_session_notice_shown"`
	// RetainSince: live retain only takes sessions started after it; older
	// ones belong to backfill (decision 0050).
	RetainSince *time.Time `json:"retain_since,omitempty"`
	// Client is Claude Code's entry. It keeps the key "client" that every
	// older binary reads: one run after a downgrade still finds the
	// profile client install wired, never the shell's. Read and write it
	// through ClientOf and ClientFor.
	Client *Client `json:"client,omitempty"`
	// Clients: every other coding tool's entry, by harness id ("codex").
	// An older binary keeps the key as it found it (extra).
	Clients map[string]*Client `json:"clients,omitempty"`
	// Scheduler: the OS entries `jobs install` wrote (decision 0025).
	Scheduler *Scheduler `json:"scheduler,omitempty"`
	// RestoreEpoch: the bank's restore epoch the cursors were last
	// reconciled with (decision 0044).
	RestoreEpoch *RestoreEpoch `json:"restore_epoch,omitempty"`
	// UpdateCheck: the last release check of `jobs maintain` or `update
	// check` (SPEC §11.7), read by the SessionStart banner and doctor.
	UpdateCheck *UpdateCheck `json:"update_check,omitempty"`
	// SelfCheck: the running binary's check of itself against the signed
	// checksums.txt next to it (SPEC §11.1), made once per binary.
	SelfCheck *SelfCheck `json:"self_check,omitempty"`
	// AutoApply: the release jobs maintain failed to apply, skipped until
	// a newer one appears or update apply is run by hand.
	AutoApply *AutoApply `json:"auto_apply,omitempty"`
	// BackupVerify: the last `backup verify` that ran to its comparison
	// (0067 block 4: doctor's reference-server check reads it).
	BackupVerify *BackupVerify `json:"backup_verify,omitempty"`
	// Tombstones: the documents `forget --purge` deleted, never pruned,
	// mirrored into the bank's control bank (M5 review rules): what they
	// held is never sent again, after a restore or a reinstall either.
	Tombstones []Tombstone `json:"tombstones,omitempty"`
	// PurgeHold: the last reconcile could not purge again the tombstoned
	// documents the server holds; every send holds until one does
	// (issue 285 review LOW-4). Doctor shows it.
	PurgeHold *PurgeHold `json:"purge_hold,omitempty"`
	// PurgeGuard: the periodic look for tombstoned documents a client
	// unaware of tombstones wrote again (backsight issue 5).
	PurgeGuard *PurgeGuard `json:"purge_guard,omitempty"`
	// ConsentHostID: the random local id that keys Preview acknowledgments
	// before the bank has a server id. Generated in memory before asking;
	// callers save it only after the acknowledgment is accepted.
	ConsentHostID string `json:"consent_host_id,omitempty"`
	// Consent is the active acknowledged Preview scope bound to the current
	// server credential. Nil means an ordinary, non-Preview configuration.
	Consent *consent.Record `json:"consent,omitempty"`
	// ServerLLM is the complete LLM scope last deployed on this host. It
	// lets recovery restore a hand-edited provider or endpoint exactly.
	ServerLLM *consent.LLMScope `json:"server_llm,omitempty"`
	// RemoteServer: the server this client joined (connect); nil on a
	// machine that joined none, which checks no server id.
	RemoteServer *RemoteServer `json:"remote_server,omitempty"`
	// SendsGeneration only grows, never goes back: connect (or connect
	// --undo) raises it as it starts this PC's sends over for another
	// server (moving the sends aside), again once its config and key are
	// written, and a rollback of either raises it once more. A process
	// that read it before its config sends nothing once it changed
	// (retain.Flusher.SendsGeneration).
	SendsGeneration int `json:"sends_generation,omitempty"`
	// RuntimeSwitch: the last `server runtime switch` (decision 0078). A
	// running one whose owner is gone was cut off: doctor names it, and its
	// rerun first puts the source back.
	RuntimeSwitch *RuntimeSwitch `json:"runtime_switch,omitempty"`
	// SubagentSweep: the last sweep of the stored subagent reports that
	// fail the report gate (jobs maintain, decision 0083 C3); it runs again
	// when the gate, the bank or the restore epoch differs.
	SubagentSweep *SubagentSweep `json:"subagent_sweep,omitempty"`

	// extra holds fields this binary does not know (written by a newer
	// minor version), saved back unchanged.
	extra map[string]json.RawMessage
}

type plain State // State without its JSON methods

// EnsureConsentHostID returns the stable local Preview host id, generating
// it in memory when absent. It does not write state.json: a refused
// acknowledgment must leave the host untouched.
func (s *State) EnsureConsentHostID() (string, error) {
	if s.ConsentHostID != "" {
		return s.ConsentHostID, nil
	}
	id, err := consent.NewHostID()
	if err != nil {
		return "", err
	}
	s.ConsentHostID = id
	return id, nil
}

func (s *State) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*plain)(s)); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		return err
	}
	for _, k := range knownKeys() {
		delete(all, k)
	}
	if len(all) > 0 {
		s.extra = all
	}
	return nil
}

func (s State) MarshalJSON() ([]byte, error) {
	if s.AppliedMigrations == nil {
		s.AppliedMigrations = []string{}
	}
	known, err := json.Marshal(plain(s))
	if err != nil || len(s.extra) == 0 {
		return known, err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(known, &all); err != nil {
		return nil, err
	}
	for k, v := range s.extra {
		if _, ok := all[k]; !ok {
			all[k] = v
		}
	}
	return json.Marshal(all)
}

func knownKeys() []string {
	t := reflect.TypeOf(plain{})
	keys := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// RuntimeSwitch is a switch of the server between runtimes (decision
// 0078), from its first change on.
type RuntimeSwitch struct {
	From string `json:"from"`
	To   string `json:"to"`
	Step string `json:"step"` // running | done | rolled-back
	// PID and Since are the switch's process and its start, as a lock's
	// owner: a reused PID is not this run.
	PID     int       `json:"pid"`
	Since   time.Time `json:"since"`
	At      time.Time `json:"at"` // the step's time
	Backup  string    `json:"backup,omitempty"`
	Overlap float64   `json:"overlap,omitempty"` // the recall probes' overlap@10, once done
	// OverlapBeyondTies also counts the near-tie swaps as found (issue
	// #123): the one stats and doctor show. Absent from a switch recorded
	// before it.
	OverlapBeyondTies float64 `json:"overlap_beyond_near_ties,omitempty"`
	// KeptBytes is the size of what server runtime clean deletes of the
	// runtime switched from, measured at KeptAt (once done): doctor shows
	// it without sizing it again (docker system df, du) at every run.
	KeptBytes int64     `json:"kept_bytes,omitempty"`
	KeptAt    time.Time `json:"kept_at,omitzero"`
}

// Running reports a switch whose process still runs: another one waits.
// A running record whose process is gone was cut off.
func (r RuntimeSwitch) Running() bool {
	return r.Step == "running" && r.PID > 0 && ownerAlive(Owner{PID: r.PID, Since: r.Since})
}

// Scheduler is what `jobs install` set up: the scheduler kind and the files
// it wrote, so that `jobs uninstall` and doctor know them.
type Scheduler struct {
	Kind        string    `json:"kind"` // systemd | launchd | schtasks
	Files       []string  `json:"files,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
	// Digest identifies the commands that created Task Scheduler tasks,
	// which have no files to compare (scheduler.Plan.Digest).
	Digest string `json:"commands_sha256,omitempty"`
}

// UpdateCheck is the outcome of the last release check. A failed check
// sets Error and keeps the newest release the last good one found.
type UpdateCheck struct {
	CheckedAt time.Time `json:"checked_at"`
	Source    string    `json:"source"`
	Installed string    `json:"installed"`         // the binary that checked
	Latest    string    `json:"latest,omitempty"`  // the newest release newer than Installed
	Summary   string    `json:"summary,omitempty"` // Latest's one-line notes
	Newer     int       `json:"newer,omitempty"`   // releases newer than Installed
	Error     string    `json:"error,omitempty"`   // the check failed
}

// BackupVerify is the outcome of one `backup verify`: the archive (an
// absolute path), its manifest's creation time, and whether it was the
// newest archive in backup.dir when it was verified.
type BackupVerify struct {
	Archive    string    `json:"archive"`
	CreatedAt  time.Time `json:"created_at"`
	Newest     bool      `json:"newest"`
	OK         bool      `json:"ok"`
	VerifiedAt time.Time `json:"verified_at"`
}

// AutoApply is the last failed auto-apply of jobs maintain.
type AutoApply struct {
	Failed string    `json:"failed"` // the release version
	Code   int       `json:"code"`   // update apply's exit code
	Error  string    `json:"error"`
	At     time.Time `json:"at"`
}

// SelfCheck is one binary's check of itself: the binary is named by its
// path, version, size and modification time, so a replaced binary is
// checked again.
type SelfCheck struct {
	Version   string    `json:"version"`
	Exe       string    `json:"exe"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"mod_time"`
	Status    string    `json:"status"` // verified | unsigned | failed
	Detail    string    `json:"detail,omitempty"`
	KeyID     string    `json:"key_id,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// PurgeHold is what a failed purge again left on the server.
type PurgeHold struct {
	Bank      string `json:"bank"`
	Documents int    `json:"documents"` // tombstoned documents left to purge again
	// Unchecked: a read failed, so whether the server holds them is not
	// known yet.
	Unchecked bool      `json:"unchecked,omitempty"`
	Error     string    `json:"error"`
	At        time.Time `json:"at"`
}

// SubagentSweep records a finished sweep of the subagent reports of Bank
// that failed Gate (retain.SubagentGate), at restore epoch Epoch (a
// restore brings swept reports back): how many it read and purged.
type SubagentSweep struct {
	Bank    string    `json:"bank"`
	Gate    string    `json:"gate"`
	Epoch   int       `json:"epoch,omitempty"`
	At      time.Time `json:"at"`
	Checked int       `json:"checked"`
	Purged  int       `json:"purged"`
}

// PurgeGuard is where the look for recreated purged documents stands:
// Hindsight 1.1.0 recreates a deleted document on append, so an older
// binary, or any client unaware of tombstones, can bring a purged id back.
type PurgeGuard struct {
	Bank string `json:"bank"`
	// Newest: the creation time, in the server's clock, of the newest
	// document seen; the next look lists the documents created since, less
	// an overlap.
	Newest time.Time `json:"newest,omitempty"`
	// FullAt: the last look at every tombstone (jobs maintain, retain
	// purge-again), for the record: the daily job makes one whatever it
	// says. CheckedAt: the last look of any kind.
	FullAt    time.Time `json:"full_at,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	// Waiting: tombstoned documents the server holds again, not purged
	// again yet, and why. Each look reads them again.
	Waiting []Recreated `json:"waiting,omitempty"`
	// Purged: the documents the last purge again removed, and when.
	Purged   []string  `json:"purged,omitempty"`
	PurgedAt time.Time `json:"purged_at,omitempty"`
	// Repeats: when each document was purged again unattended, within the
	// last day (a sliding window): an older client that keeps writing to
	// one is left to the user past a few.
	Repeats []Repurge `json:"repeats,omitempty"`
}

// Repurge is when one document was purged again, oldest first.
type Repurge struct {
	Document string      `json:"document"`
	At       []time.Time `json:"at"`
}

// Recreated is a tombstoned document the server holds again.
type Recreated struct {
	Document string `json:"document"`
	Session  string `json:"session,omitempty"`
	Project  string `json:"project,omitempty"`
	Why      string `json:"why,omitempty"`
	// NeedsUser: it waits for the user (consent, an older client to
	// update), not for the next look.
	NeedsUser bool `json:"needs_user,omitempty"`
}

// RestoreEpoch is the bank restore epoch this client reconciled with.
type RestoreEpoch struct {
	Bank         string    `json:"bank"`
	Epoch        int       `json:"epoch"`
	ReconciledAt time.Time `json:"reconciled_at"`
	// RestoredAt: the epoch's restored_at, its identity. A host restored
	// elsewhere from an older archive may write a number this client
	// already holds, or a lower one: another restored_at says it is
	// another restore. Zero: recorded before it was (or epoch 0).
	RestoredAt time.Time `json:"restored_at,omitempty"`
}

// Tombstone is one document a purge deleted, read just before the delete.
// A conversation document's records up to LastUUID (and, for Legacy, every
// project's records up to it) count as sent: no reconcile, resync,
// retry-quarantine or backfill sends them again. Later records of the
// session still go.
type Tombstone struct {
	Bank     string `json:"bank"`
	Document string `json:"document"`
	Session  string `json:"session,omitempty"`
	// Project: the project the document's last segment was sent for.
	Project  string `json:"project,omitempty"`
	LastUUID string `json:"last_uuid,omitempty"`
	// Legacy: the record up to which the document held every project's
	// records (a build from before per-project documents wrote it).
	Legacy string `json:"legacy_last_uuid,omitempty"`
	// ContentSHA256: a note's text, hashed: a backfill replays a save
	// under another document id than the one stored live.
	ContentSHA256 string    `json:"content_sha256,omitempty"`
	PurgedAt      time.Time `json:"purged_at"`
}

// same: one purge of one document, whenever it was recorded.
func (t Tombstone) same(o Tombstone) bool {
	return t.Bank == o.Bank && t.Document == o.Document && t.LastUUID == o.LastUUID && t.Legacy == o.Legacy
}

// AddTombstones adds the tombstones s does not hold yet and returns how
// many it added.
func (s *State) AddTombstones(ts ...Tombstone) int {
	n := 0
	for _, t := range ts {
		if !slices.ContainsFunc(s.Tombstones, t.same) {
			s.Tombstones = append(s.Tombstones, t)
			n++
		}
	}
	return n
}

// SameBank reports whether two bank names a record carries are one bank:
// equal, or the legacy name and the one bank rename moved it to. A record
// that missed the move (a crash mid-way, a restore from before it) stays
// the bank's, so it never causes a whole session to be sent again or a
// purge to be forgotten.
func SameBank(a, b string) bool {
	if a == b {
		return true
	}
	pair := func(x, y string) bool { return x == config.LegacyBank && y == config.DefaultBank }
	return pair(a, b) || pair(b, a)
}

// TombstonesOf are the tombstones of bank.
func (s State) TombstonesOf(bank string) []Tombstone {
	var out []Tombstone
	for _, t := range s.Tombstones {
		if SameBank(t.Bank, bank) {
			out = append(out, t)
		}
	}
	return out
}

// EpochOf is the restore epoch recorded for bank: 0 when none was (every
// install before M5, or another bank).
func (s State) EpochOf(bank string) int {
	if s.RestoreEpoch == nil || !SameBank(s.RestoreEpoch.Bank, bank) {
		return 0
	}
	return s.RestoreEpoch.Epoch
}

// Harness ids: the coding tools backsight wires, as the harness: tag of
// their conversations names them.
const (
	HarnessClaudeCode = harnessid.ClaudeCode
	HarnessCodex      = harnessid.Codex
	HarnessVibe       = harnessid.Vibe
)

// Client remembers, for one coding tool, its settings as they were before
// backsight first changed them, so uninstall can offer them back (decision
// 0052), and the profile client install wired.
type Client struct {
	// RetentionBefore: absent = not recorded yet; null = the key was absent.
	RetentionBefore json.RawMessage `json:"retention_before,omitempty"`
	// Profile is the tool's directory client install wired ("" = its
	// default, ~/.claude for Claude Code). It is recorded once, at install,
	// and every later command uses it: never the shell's CLAUDE_CONFIG_DIR
	// (or the like) of the moment. ShimPrevious the binary the shim ran
	// before, for a rollback (in Claude Code's entry, where older binaries
	// write it).
	Profile      string `json:"profile,omitempty"`
	ShimPrevious string `json:"shim_previous,omitempty"`
	// PluginVersion is the integration client install generated for a
	// tool other than Claude Code (whose version stays State.PluginVersion,
	// where older binaries read it): "" while that tool is not wired.
	PluginVersion string `json:"plugin_version,omitempty"`
	// MemoriesOff: backsight turned the tool's own memories off (Codex,
	// with the user's consent); uninstall turns them on again.
	MemoriesOff bool `json:"memories_off,omitempty"`
	// ShimSHA256 is the sha256 of the program the shim ran when client
	// install wired the tool (Codex): the tool trusts backsight's hooks
	// by their declaration, never by that program, so doctor reports one
	// whose hash differs (decision 0085 D5). "" when not recorded.
	ShimSHA256 string `json:"shim_sha256,omitempty"`
	// WiredAt is when client install last wired the tool (Codex): doctor
	// judges whether its hooks run on the sessions started since.
	WiredAt time.Time `json:"wired_at,omitzero"`
}

// ClientOf is the entry of the coding tool harness (a harness id), nil
// when none was recorded.
func (s State) ClientOf(harness string) *Client {
	if harness == HarnessClaudeCode {
		return s.Client
	}
	return s.Clients[harness]
}

// ClientFor is the entry of harness, made empty when none was recorded.
func (s *State) ClientFor(harness string) *Client {
	if c := s.ClientOf(harness); c != nil {
		return c
	}
	c := &Client{}
	if harness == HarnessClaudeCode {
		s.Client = c
		return c
	}
	if s.Clients == nil {
		s.Clients = map[string]*Client{}
	}
	s.Clients[harness] = c
	return c
}

// ProfileOf is the profile client install recorded for harness: "" for
// the tool's default directory, or when nothing was recorded.
func (s State) ProfileOf(harness string) string {
	if c := s.ClientOf(harness); c != nil {
		return c.Profile
	}
	return ""
}

// RemoteServer is the server this client joined, by the id its data holds
// (retain.ServerDocument): another server answering at URL holds every send
// until connect runs again (decision 0073).
type RemoteServer struct {
	ID          string    `json:"id"`
	URL         string    `json:"url"`
	ConnectedAt time.Time `json:"connected_at"`
	// Mismatch: the id another server answered with at the last check
	// ("none" for a server without one); "" while the joined one answers.
	// Doctor, the session banner and store read it.
	Mismatch   string    `json:"mismatch,omitempty"`
	MismatchAt time.Time `json:"mismatch_at,omitempty"`
}

// Backfill tracks the replay of past transcripts (decision 0037).
type Backfill struct {
	Done      int       `json:"done"`
	Total     int       `json:"total"`
	StartedAt time.Time `json:"started_at"`
	// Budget (decision 0051): a cap in currency or in tokens and the spend
	// measured so far.
	MaxCost     float64 `json:"max_cost,omitempty"`
	MaxTokens   int64   `json:"max_tokens,omitempty"`
	Currency    string  `json:"currency,omitempty"`
	SpentCost   float64 `json:"spent_cost"`
	SpentTokens int64   `json:"spent_tokens"`
	// StartDay (UTC) and its token sums when the backfill started: spend is
	// the start day's increase plus every later day.
	StartDay  string   `json:"start_day"`
	StartBase [4]int64 `json:"start_base"` // input, cached, output, thoughts
	// Paused: budget | server | measure | interrupted | "" (running).
	Paused            string `json:"paused,omitempty"`
	AllowSubscription bool   `json:"allow_subscription,omitempty"`
	// PreviewConsent is the exact historical scope this queue was explicitly
	// allowed to send on. Jobs ticks compare it with the current acknowledgment.
	PreviewConsent *consent.Record `json:"preview_consent,omitempty"`
	Filters        string          `json:"filters,omitempty"`  // since|project|projects-dir of the queue
	Sessions       []string        `json:"sessions,omitempty"` // still to send, oldest first
	// FoldWaits: the queued sessions the last run left for later because
	// their project is folded into one that may be kept out of memory on
	// this PC (path: why). They hold no import back (Blocks).
	FoldWaits map[string]string `json:"fold_waits,omitempty"`
}

// Blocks reports whether the queue holds a session to send before
// imported files: one that does not wait on a fold.
func (b *Backfill) Blocks() bool {
	return b != nil && slices.ContainsFunc(b.Sessions, func(p string) bool { _, waits := b.FoldWaits[p]; return !waits })
}

// Waiting lists the queued sessions that wait on a fold (FoldWaits), and
// why the first one does.
func (b *Backfill) Waiting() (n int, why string) {
	if b == nil {
		return 0, ""
	}
	for _, p := range b.Sessions {
		if w, ok := b.FoldWaits[p]; ok {
			n, why = n+1, cmp.Or(why, w)
		}
	}
	return n, why
}

// Load reads path; a missing file is an empty state of the current schema.
// Load then Save is not safe against concurrent writers: use Update.
func Load(path string) (State, error) {
	s := State{SchemaVersion: SchemaVersion, AppliedMigrations: []string{}}
	raw, err := fsutil.ReadFileShared(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	if s.SchemaVersion > SchemaVersion {
		return s, fmt.Errorf("%s: schema_version %d was written by a newer backsight (this one reads %d)", path, s.SchemaVersion, SchemaVersion)
	}
	return s, nil
}

// Save writes s atomically with mode 0600.
func Save(path string, s State) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, append(raw, '\n'), 0o600)
}

// Update loads state.json, applies fn and saves it, under the state lock.
// It never waits: a held lock returns the *HeldError (a stale one is
// taken over). fn's error aborts
// without writing.
func Update(d paths.Dirs, command string, fn func(*State) error) error {
	l, _, err := Acquire(filepath.Join(d.LocksDir(), "state.lock"), command)
	if err != nil {
		return err
	}
	defer func() { _ = l.Release() }()
	s, err := Load(d.StateFile())
	if err != nil {
		return err
	}
	if err := fn(&s); err != nil {
		return err
	}
	return Save(d.StateFile(), s)
}

// LockWaitHook runs each time UpdateWithin or SaveWithin found the state
// lock held, before it waits to try again; tests (of the callers too)
// release the lock there.
var LockWaitHook = func() {}

// UpdateWithin is Update that waits for a held state lock, up to wait:
// update apply's record and rollback must not fail on a tick or a hook
// writing state.json at that moment. fn's own error is not retried.
func UpdateWithin(d paths.Dirs, command string, wait time.Duration, fn func(*State) error) error {
	deadline := time.Now().Add(wait)
	for {
		err := Update(d, command, fn)
		var held *HeldError
		if !errors.As(err, &held) || time.Now().After(deadline) {
			return err
		}
		LockWaitHook()
		time.Sleep(50 * time.Millisecond)
	}
}

// SaveWithin writes raw as state.json under the state lock, waiting for it
// up to wait (a rollback putting back the state as it was); nil removes it.
func SaveWithin(d paths.Dirs, command string, wait time.Duration, raw []byte) error {
	deadline := time.Now().Add(wait)
	for {
		l, _, err := Acquire(filepath.Join(d.LocksDir(), "state.lock"), command)
		var held *HeldError
		if errors.As(err, &held) && time.Now().Before(deadline) {
			LockWaitHook()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err != nil {
			return err
		}
		if raw == nil {
			err = os.Remove(d.StateFile())
			if errors.Is(err, fs.ErrNotExist) {
				err = nil
			}
		} else {
			err = fsutil.WriteAtomic(d.StateFile(), raw, 0o600)
		}
		_ = l.Release()
		return err
	}
}
