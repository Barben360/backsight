package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consentgate"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/telemetry"
)

func notesOutbox(d paths.Dirs) retain.Outbox { return retain.NotesOutbox(d) }

// notesOutboxFor is the notes outbox with the size limits of hooks.outbox_warn_mb
// and hooks.outbox_max_mb, and the report gate of hooks.subagent_report_min_chars:
// use it wherever notes are appended or flushed.
func notesOutboxFor(d paths.Dirs, home string, cfg config.Config) retain.Outbox {
	ob := retain.NotesOutbox(d).WithLimitsMB(cfg.Hooks.OutboxWarnMB, cfg.Hooks.OutboxMaxMB)
	ob.ReportMinChars = cfg.Hooks.SubagentReportMinChars // what it flushes follows the report gate
	ob.Canonical = cfg.Projects.Canonical                // a note queued before a fold
	ob.FoldKeptOut = foldKeptOut(d, home, cfg)
	return ob
}

// notesGate is the gate of a notes flush: started (this PC's sends were not
// started over), then what holds the sessions of a Mistral Public Preview
// server: a key change to finish, terms to accept.
func notesGate(d paths.Dirs, cfg config.Config, started func() error) func() error {
	return func() error {
		if err := started(); err != nil {
			return err
		}
		return consentHold(d, cfg)
	}
}

// consentHold is why nothing may be extracted on the server now, nil when it may.
func consentHold(d paths.Dirs, cfg config.Config) error {
	if err := retain.PendingRotationHold(d); err != nil {
		return err
	}
	return consentgate.Check(d, cfg.LLM, cfg.Server.Mode == "remote")
}

type storeResult struct {
	Status   string `json:"status"` // stored | queued
	Document string `json:"document"`
	Project  string `json:"project"`
	Kind     string `json:"kind"`
	Warning  string `json:"warning,omitempty"`
}

// storeRefusal is the error of a refused store and the reason its store
// event records (telemetry.StoreReasons): the error's text is never
// recorded.
type storeRefusal struct {
	reason      string
	secretKinds []string // reason secret: the kinds of what was found (redact.Kinds)
	err         error
}

func (r *storeRefusal) Error() string { return r.err.Error() }
func (r *storeRefusal) Unwrap() error { return r.err }

// refuse is err as a store refused for reason.
func refuse(reason string, err error) error { return &storeRefusal{reason: reason, err: err} }

// refusalReason is the reason of a refused store's error, other when it
// names none.
func refusalReason(err error) string {
	var r *storeRefusal
	if errors.As(err, &r) {
		return r.reason
	}
	return telemetry.StoreReasonOther
}

// refusedSecretKinds is the kinds of what a refused store's error found,
// nil when it was not refused for a secret.
func refusedSecretKinds(err error) []string {
	var r *storeRefusal
	if errors.As(err, &r) {
		return r.secretKinds
	}
	return nil
}

// noteKind is kind when it is a real note kind, else "": telemetry never
// holds what a caller typed.
func noteKind(kind string) string {
	if _, ok := retain.Kinds[kind]; !ok {
		return ""
	}
	return kind
}

// storeEvent is the telemetry of one store call: refused when nothing was
// queued (why: err's reason) or the server quarantined the note, updated
// when the note replaces memories, else saved. The kind is kept only when
// it is a real note kind.
func storeEvent(kind string, res storeResult, replaces bool, err error) telemetry.Store {
	kind = noteKind(kind)
	switch {
	case res.Status == "rejected":
		return telemetry.Store{Result: "refused", Kind: kind, Reason: telemetry.StoreReasonServer}
	case res.Document == "":
		return telemetry.Store{Result: "refused", Kind: kind, Reason: refusalReason(err), SecretKinds: refusedSecretKinds(err)}
	case replaces:
		return telemetry.Store{Result: "updated", Kind: kind}
	}
	return telemetry.Store{Result: "saved", Kind: kind}
}

func kindList() string {
	var k []string
	for name := range retain.Kinds {
		k = append(k, name)
	}
	sort.Strings(k)
	return strings.Join(k, ", ")
}

func newStoreCmd(e *env) *cobra.Command {
	var kind, proj string
	cmd := &cobra.Command{
		Use:   "store --kind <kind> <text>",
		Short: "Store one durable fact (a decision, correction, convention, pitfall, state or lesson)",
		Args:  usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			generation := sendsGeneration(d) // before the config it goes with
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			cwd, _ := os.Getwd()
			sid := noteSession(shellSessionHere(), os.Getenv("CLAUDE_CODE_SESSION_ID"))
			res, failed := storeNote(cmd.Context(), d, home, cfg, sec, generation, sid, cwd, kind, proj, strings.Join(args, " "))
			telemetry.New(d.State, telemetry.Common{Session: sid, BinaryVersion: buildinfo.Version}).Emit(storeEvent(kind, res, false, failed))
			if res.Document == "" {
				return failed // refused before anything was queued
			}
			return e.report("store", res, func() string { return storeText(res) }, failed)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "decision, correction, convention, pitfall, state or lesson")
	cmd.Flags().StringVar(&proj, "project", "", `project tag (default: the current directory's project; "transverse" only for a user-wide rule)`)
	return cmd
}

// sendsGeneration is this PC's sends generation now, read before the
// config a process sends with: once connect started the sends over, a
// process holding the old config sends nothing (sendsGate). -1 when
// state.json cannot be read: no send from this process.
func sendsGeneration(d paths.Dirs) int {
	st, err := state.Load(d.StateFile())
	if err != nil {
		return -1
	}
	return st.SendsGeneration
}

// sendsGate refuses once this PC's sends generation is no longer
// generation: connect started the sends over for another server since
// the process loaded its config (retain.ErrStartedOver).
func sendsGate(d paths.Dirs, generation int) func() error {
	return func() error {
		st, err := state.Load(d.StateFile())
		if err != nil {
			return err
		}
		if st.SendsGeneration != generation {
			return retain.ErrStartedOver
		}
		return nil
	}
}

// startedOverText says why a sends gate refused command's write: connect
// moved this PC to another server since command read its config
// (retain.ErrStartedOver), or the generation cannot be read.
func startedOverText(err error, command string) string {
	if errors.Is(err, retain.ErrStartedOver) {
		return "this PC joined another server (backsight connect) since " + command + " read its config"
	}
	return "this PC's sends generation cannot be read (" + err.Error() + ")"
}

// noteOptions is what a correction from memory_credit adds to its note:
// the memories it replaces and the evidence; checked when the caller ran
// checkNote on the same note before asking the server anything.
type noteOptions struct {
	Replaces []string
	Evidence string
	checked  bool
	// byDefault: nobody asked for the project, it is the session's.
	byDefault bool
	// projectArg names the project argument in the caller's syntax for a
	// refusal (noteTarget); nil: backsight store's, --project.
	projectArg func(string) string
}

// storeNote validates and queues one note, then tries to send it now (the
// outbox keeps it otherwise), unless connect started this PC's sends over
// since generation was read with cfg: then the next jobs tick sends it.
// Shared by the CLI, memory_store and memory_credit (opts: at most one).
func storeNote(ctx context.Context, d paths.Dirs, home string, cfg config.Config, sec config.Secrets, generation int, sid, cwd, kind, proj, text string, opts ...noteOptions) (storeResult, error) {
	if !slices.ContainsFunc(opts, func(o noteOptions) bool { return o.checked }) {
		if err := checkNote(d, home, cfg, sid, cwd, kind, proj, noteText, text); err != nil {
			return storeResult{}, err
		}
	}
	text = strings.TrimSpace(text)
	arg, asked := cliProjectArg, proj
	for _, o := range opts {
		if o.projectArg != nil {
			arg = o.projectArg
		}
		if o.byDefault {
			asked = ""
		}
	}
	proj, err := noteTarget(cfg, proj, resolverFor(home, cfg).Project(cwd), arg)
	if err != nil {
		return storeResult{}, err
	}
	n := retain.NewNote(cfg.Server.Bank, kind, proj, text, now())
	n.Project = namedBefore(cfg, home, cwd, asked, proj)
	n.Session = sid
	for _, o := range opts {
		n.Replaces, n.Evidence = o.Replaces, o.Evidence
	}
	ob := notesOutboxFor(d, home, cfg)
	warn, err := ob.Append(n)
	if err != nil {
		return storeResult{}, refuse(telemetry.StoreReasonOutbox, blocked(err))
	}
	res := storeResult{Status: "queued", Document: n.DocumentID, Project: proj, Kind: kind}
	var failed error
	if warn {
		res.Warning = fmt.Sprintf("the notes outbox is over %d MB: the server has not accepted notes for a while", cfg.Hooks.OutboxWarnMB)
	}
	machineID, _ := retain.MachineID(d.State)
	if state.MaintenanceHeld(d.MaintenanceLock()) {
		res.Warning = "maintenance in progress: the note goes out after it"
	} else if otherServer(d, cfg) != nil {
		res.Warning = "a different server answers at the joined address: the note waits on this PC; run backsight doctor"
	} else if hold := extractionHold(d, cfg.Server.Bank); hold != "" {
		res.Warning = hold + ": the note goes out once it works again; run backsight doctor"
	} else if err := consentHold(d, cfg); err != nil {
		res.Warning = "the note waits on this PC: " + err.Error()
	} else if cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 15*time.Second); err == nil {
		fctx, cancel := context.WithTimeout(ctx, storeFlushBudget)
		ob.Gate = notesGate(d, cfg, sendsGate(d, generation))
		fr, err := ob.Flush(fctx, cl, cfg.Server.Bank, machineID)
		cancel()
		emitNoteEvents(d.State, fr)
		if errors.Is(err, retain.ErrStartedOver) {
			res.Warning = "this PC joined another server since this process started: the note goes out with the next jobs tick"
		}
		switch {
		case err != nil && !slices.Contains(fr.SentDocs, n.DocumentID):
		case slices.Contains(fr.QuarantinedDocs, n.DocumentID):
			res.Status = "rejected"
			failed = &output.Error{Code: output.Blocked, Message: "the server refused the note (" + fr.LastError + "); it is kept in quarantine: see backsight doctor"}
		case slices.Contains(fr.SentDocs, n.DocumentID):
			res.Status = "stored"
		}
	}
	return res, failed
}

// noteSession is the session a note names in its metadata (decision 0083
// C8): the one found, else the one Claude Code gave the process
// (CLAUDE_CODE_SESSION_ID), when it is an id; "" when neither.
func noteSession(found, given string) string {
	if found != "" {
		return found
	}
	if session.ValidID(given) {
		return given
	}
	return ""
}

// otherServer is the mismatch the last check recorded: another server
// answers at the joined address (Flusher.Reconcile records it, decision
// 0073), and nothing is sent or written to it; nil otherwise. Read from
// state.json: no request on the hot path. Only a client (server.mode
// remote) holds: a record left after a switch to local holds nothing.
func otherServer(d paths.Dirs, cfg config.Config) *retain.ServerMismatch {
	if cfg.Server.Mode != "remote" {
		return nil
	}
	st, err := state.Load(d.StateFile())
	if err != nil || st.RemoteServer == nil || st.RemoteServer.Mismatch == "" {
		return nil
	}
	return &retain.ServerMismatch{Want: st.RemoteServer.ID, Got: st.RemoteServer.Mismatch}
}

// otherServerRefusal refuses a command that writes to the server while
// another server answers at the joined address, before any write.
func otherServerRefusal(d paths.Dirs, cfg config.Config) error {
	if mm := otherServer(d, cfg); mm != nil {
		return &output.Error{Code: output.Blocked, Message: mm.Error() + "; nothing was changed (backsight doctor)"}
	}
	return nil
}

// storeFlushBudget bounds the immediate send: a backlog left by an outage
// is the jobs tick's work, not the caller's wait.
const storeFlushBudget = 10 * time.Second

// TransverseKeyword names the transverse project in tool calls, whatever
// the configured aliases are.
const TransverseKeyword = retain.TransverseKeyword

// noteChecked, when set (tests), runs at each checkNote.
var noteChecked func()

// checkNote refuses a note before anything leaves the machine: bad kind,
// empty text, a secret, or a session, directory or project opted out of
// memory (SPEC §7, §13; notes honour pause and opt-outs, 0051). The secret
// check reads text as the note keeps it, without the blanks around it; name
// is how a refusal calls text.
func checkNote(d paths.Dirs, home string, cfg config.Config, sid, cwd, kind, proj, name, text string) error {
	if noteChecked != nil {
		noteChecked()
	}
	if !retain.Kinds[kind] {
		return refuse(telemetry.StoreReasonKind, &output.Error{Code: output.Usage, Message: fmt.Sprintf(retain.RefusedKind, kind, kindList())})
	}
	if strings.TrimSpace(text) == "" {
		return refuse(telemetry.StoreReasonEmpty, &output.Error{Code: output.Usage, Message: retain.RefusedEmpty})
	}
	if !cfg.Components.Write {
		return refuse(telemetry.StoreReasonWriteOff, &output.Error{Code: output.Blocked, Message: "components.write is off in config.toml: another integration writes to this bank; nothing stored"})
	}
	if !validProject(proj) {
		return refuse(telemetry.StoreReasonProject, &output.Error{Code: output.Usage, Message: retain.RefusedName})
	}
	if err := secretRefusal(storedText{name: name, text: strings.TrimSpace(text), given: text}); err != nil {
		return err
	}
	if sid != "" {
		if paused, why := session.Paused(d.SessionsDir(), sid); paused {
			return refuse(telemetry.StoreReasonPaused, &output.Error{Code: output.Blocked, Message: fmt.Sprintf(retain.RefusedPaused, why)})
		}
	}
	res := project.New(home, cfg.Projects.Transverse)
	if out, why := res.OptedOut(cwd, cfg.Privacy.ExcludePaths); out {
		return refuse(telemetry.StoreReasonExcluded, &output.Error{Code: output.Blocked, Message: fmt.Sprintf(retain.RefusedDirectory, why)})
	}
	if proj != "" && !isPool(cfg, proj) && proj != res.Project(cwd) {
		if out, why := projectKeptOut(d, cfg, res, proj); out {
			return refuse(telemetry.StoreReasonExcluded, &output.Error{Code: output.Blocked, Message: fmt.Sprintf(retain.RefusedProject, safeProject(proj), why)})
		}
	}
	return foldedNoteRefusal(d, home, cfg, cwd, proj)
}

// projectKeptOut reports whether project proj is kept out of memory on
// this machine, and why, from its name alone
// (retain.Attributor.ProjectKeptOut, which the replay of saved notes uses
// too). Never on a hook's path.
func projectKeptOut(d paths.Dirs, cfg config.Config, res *project.Resolver, proj string) (bool, string) {
	return attributor(d, cfg, res).ProjectKeptOut(proj, d.FamiliesFile())
}

// validProject: a project name given by a caller ("" = the default).
func validProject(p string) bool {
	if len([]rune(p)) > 64 {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// noteTarget is the project a note goes to: the one asked for, else the
// current one. The transverse pool is shown in every project, so a note
// goes there only when asked for by name (the keyword or an alias, mapped
// to the first alias: one pool, SPEC §4); a note without a project in a
// directory of the pool (home, ~/.claude) is refused, naming the exact
// argument to add, arg of the project (decision 0072 M6).
func noteTarget(cfg config.Config, asked, current string, arg func(string) string) (string, error) {
	switch {
	case asked != "":
		return canonicalProject(cfg, asked), nil
	case isPool(cfg, current):
		return "", refuse(telemetry.StoreReasonNoProject, &output.Error{Code: output.Usage,
			Message: fmt.Sprintf(retain.RefusedNoProject, arg(TransverseKeyword), arg("<project>"))})
	}
	return current, nil
}

// namedBefore is project proj of a note as it was named before
// projects.aliases: as asked for, else ("") as its directory cwd names
// it; proj when that does not lead there. A queued note keeps that name,
// so that its send tells what an alias brings to a project from its own
// notes (foldKeptOut), and follows a fold undone meanwhile.
func namedBefore(cfg config.Config, home, cwd, asked, proj string) string {
	own := asked
	if own == "" {
		own = project.New(home, cfg.Projects.Transverse).Project(cwd)
	}
	if cfg.Projects.Canonical(own) == proj {
		return own
	}
	return proj
}

// cliProjectArg and mcpProjectArg are the argument naming project p in
// backsight store and in a memory_store call.
func cliProjectArg(p string) string { return "--project " + p }
func mcpProjectArg(p string) string { return `"project": "` + p + `"` }

// isPool: p names the transverse pool (the keyword or an alias).
func isPool(cfg config.Config, p string) bool {
	return retain.IsPool(cfg.Projects.Transverse, p)
}

// canonicalProject maps the keyword and every transverse alias to the first
// alias (one pool, SPEC §4), and a folded project to the one it was folded
// into (projects.aliases, decision 0098); any other name is kept.
func canonicalProject(cfg config.Config, p string) string {
	return retain.CanonicalProject(cfg.Projects.Transverse, cfg.Projects.Canonical(p))
}

func storeText(res storeResult) string {
	msg := fmt.Sprintf("%s (%s, project %s) %s\n", res.Status, res.Kind, res.Project, res.Document)
	if res.Status == "queued" {
		msg = fmt.Sprintf("queued (%s, project %s) %s: the server did not take it now, the next jobs tick sends it\n", res.Kind, res.Project, res.Document)
	}
	if res.Warning != "" {
		msg += "warning: " + res.Warning + "\n"
	}
	return msg
}
