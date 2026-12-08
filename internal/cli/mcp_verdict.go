package cli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
)

// The retirement a wrong or outdated verdict carries out once its checks
// passed and its correction is stored (decision 0074): a raw fact is
// invalidated on the server (reversible, never purged); an observation is
// retired through the source facts the agent names, so a first call on
// one lists them; an observation whose sources cannot be listed is hidden
// on this machine. The MCP server journals retire and hide itself: only
// it knows what the server answered.

// memory_credit's answers to a verdict, stable for the PostToolUse hook:
// the first three are credits; Sources lists facts and is none.
const (
	creditRetiredPrefix = "Retired."
	creditPartlyPrefix  = "Partly retired."
	creditHiddenPrefix  = "Hidden."
	creditSourcesPrefix = "Sources:"
	maxReason           = 300 // characters of the invalidation reason, before its note
	sourceTextChars     = 300 // characters of a source fact's text in a Sources answer
	sourcesAsk          = "Call memory_credit again with the verdict, naming the source facts that are wrong (or all of them)."
)

// sourceFact is one fact an observation is drawn from, as listed.
type sourceFact struct{ id, project, source, text string }

// retirePlan is what a verdict does with each id it names: retire (a raw
// fact), hide (no listable sources; unread among them when the server
// could not be read), skip (an observation whose facts named in the same
// call carry the verdict) or, for an observation none of whose facts is
// named, list its sources first.
type retirePlan struct {
	retire, hide, unread, skip []string
	sources                    map[string][]sourceFact // observation → its facts, in order
	listed                     []string                // the observations of sources, in id order
	of                         map[string]string       // a fact named with its skipped observation → that observation
	kinds                      map[string]string       // a raw fact → its kinds (feedback.JoinKinds), for its retirement record
	// updated: the facts an outdated verdict retires that a memory_store
	// answer of the session showed (or a Sources answer listed for one it
	// showed), each with that store's note kind: their line is the Updated
	// line (decision 0096 §5).
	updated map[string]string
}

// acted is the memories the plan retires or hides.
func (p retirePlan) acted() []string { return append(slices.Clone(p.retire), p.hide...) }

// slot is the memory the agent reported that retiring id stands for, what
// counts toward feedback.max_retirements (issue 317): the observation a
// fact was named with in this call, else the one a Sources answer of this
// session listed it for, else id itself.
func (p retirePlan) slot(id string, listedFor map[string]string) string {
	if o := p.of[id]; o != "" {
		return o
	}
	if o := listedFor[id]; o != "" {
		return o
	}
	return id
}

// listedFor maps each fact a Sources answer of the session listed to the
// observation it was listed for (the last listing wins).
func listedFor(shown []feedback.Show) map[string]string {
	out := map[string]string{}
	for _, s := range shown {
		if s.Path == feedback.PathSources && s.Of != "" {
			out[s.ID] = s.Of
		}
	}
	return out
}

// onServer runs f with the server's client, once more after a key the
// server refused was rotated in secrets.toml.
func onServer(key *mcpKey, f func(*hindsight.Client) error) error {
	sec, eng := key.get()
	err := f(eng.Client)
	if unauthorized(err) && key.refresh(sec.APIKey) {
		_, eng = key.get()
		err = f(eng.Client)
	}
	return err
}

// classify reads every id from the server before anything is stored or
// retired: a world or experience fact is retired; an observation with
// sources is skipped when one of them is named too, else its sources are
// listed; a read that fails, another type, or no sources: hidden.
func (d mcpDeps) classify(read func(id string) (hindsight.MemoryDetail, error), ids []string, owner func(string) string) retirePlan {
	plan := retirePlan{sources: map[string][]sourceFact{}, of: map[string]string{}, kinds: map[string]string{}}
	for _, id := range ids {
		m, err := read(id)
		switch {
		case err != nil:
			plan.hide = append(plan.hide, id)
			plan.unread = append(plan.unread, id)
		case m.Type == "world" || m.Type == "experience":
			plan.retire = append(plan.retire, id)
			kinds, _ := recall.KindsOf(m.Tags)
			plan.kinds[id] = feedback.JoinKinds(kinds)
		case m.Type == "observation" && len(m.Sources) > 0:
			fallback := recall.ProjectOf(m.Tags)
			if fallback == "" {
				fallback = owner(id)
			}
			var facts []sourceFact
			named := false
			for _, s := range m.Sources {
				named = named || slices.Contains(ids, s.ID)
				p := recall.ProjectOf(s.Tags)
				if p == "" {
					p = fallback
				}
				facts = append(facts, sourceFact{id: s.ID, project: p, source: recall.SourceOf(s.Tags), text: s.Text})
			}
			if named {
				plan.skip = append(plan.skip, id)
				for _, f := range facts {
					if slices.Contains(ids, f.id) && plan.of[f.id] == "" {
						plan.of[f.id] = id
					}
				}
				continue
			}
			plan.sources[id] = facts
			plan.listed = append(plan.listed, id)
		default:
			plan.hide = append(plan.hide, id)
		}
	}
	return plan
}

// memoryReader reads each of ids from the server once, on its first ask,
// and answers again from that read: correct() takes each memory's project
// from it, classify its type and sources.
func (d mcpDeps) memoryReader(ctx context.Context, key *mcpKey, ids []string) func(id string) (hindsight.MemoryDetail, error) {
	type answer struct {
		m   hindsight.MemoryDetail
		err error
	}
	cache := make(map[string]answer, len(ids))
	return func(id string) (hindsight.MemoryDetail, error) {
		if a, ok := cache[id]; ok {
			return a.m, a.err
		}
		var a answer
		a.err = onServer(key, func(cl *hindsight.Client) (err error) {
			a.m, err = cl.GetMemory(ctx, d.cfg.Server.Bank, id)
			return err
		})
		cache[id] = a
		return a.m, a.err
	}
}

// sourcesText is the answer to a first verdict on observations: the facts
// each is drawn from, one line each, for the agent to name the wrong ones.
// A fact's text is one line, so it cannot pose as another fact's line.
func sourcesText(p retirePlan) string {
	var b strings.Builder
	b.WriteString(creditSourcesPrefix + " only raw facts are retired, and an observation is drawn from them; nothing was retired or stored.\n")
	for _, obs := range p.listed {
		fmt.Fprintf(&b, "%s is drawn from:\n", safeProject(obs))
		for _, s := range p.sources[obs] {
			fmt.Fprintf(&b, "- %s %s (%s)\n", memoryTag(s.project, s.source, s.id), clip(singleLine(s.text), sourceTextChars), safeProject(s.id))
		}
	}
	b.WriteString(sourcesAsk)
	return b.String()
}

// capRefusal is the refusal of a verdict over feedback.max_retirements,
// with the command that retires each memory from a terminal.
func capRefusal(limit, done int, ids []string, owner func(string) string) error {
	reason := fmt.Sprintf("at most %d retirements per session", limit)
	var lines []string
	for _, id := range ids {
		lines = append(lines, instructions.NotRetiredLine(safeProject(owner(id)), id, reason, true))
	}
	return fmt.Errorf("retirements: at most %d per session (feedback.max_retirements), %d already: nothing stored; the user can retire them from a terminal; %s\n%s",
		limit, done, printLines(lines), strings.Join(lines, "\n"))
}

// printLines asks the agent to print lines, the feedback lines a tool
// hands back.
func printLines(lines []string) string {
	if len(lines) == 1 {
		return "Print this line in your final message:"
	}
	return "Print these lines in your final message:"
}

// retire carries out plan in id order after the correction note was
// stored: each raw fact invalidated with reason, its retire event naming
// the observation whose slot it uses (slots), each hidden one journaled. A server error stops it: the answer names what was retired
// and what was not, and only what was is journaled.
func (d mcpDeps) retire(ctx context.Context, key *mcpKey, live session.Live, verdict, note, reason string, ids []string, plan retirePlan, slots map[string]string, owner func(string) string) (string, error) {
	var retired, hidden, notRetired []string
	var failure error
	local := false // the failure is this PC's sends gate, not the server's answer
	for i, id := range ids {
		switch {
		case slices.Contains(plan.hide, id):
			hidden = append(hidden, id)
			d.journal(live, feedback.Event{Kind: feedback.KindHide, IDs: []string{id}, Verdict: verdict, Note: note, MemoryProject: canonicalProject(d.cfg, owner(id))})
		case slices.Contains(plan.retire, id):
			// Each retirement checks the sends generation: a connect
			// meanwhile moved this PC to another server.
			if failure = sendsGate(d.dirs, d.generation)(); failure != nil {
				failure, local = d.joinedElsewhere(failure), true
			} else {
				failure = onServer(key, func(cl *hindsight.Client) error {
					return cl.Invalidate(ctx, d.cfg.Server.Bank, id, reason, false)
				})
			}
			if failure == nil {
				retired = append(retired, id)
				var of string // the observation reported, whose slot this fact uses
				if slots[id] != id {
					of = slots[id]
				}
				d.journal(live, feedback.Event{Kind: feedback.KindRetire, IDs: []string{id}, Verdict: verdict, Outcome: "invalidated", Note: note, MemoryProject: canonicalProject(d.cfg, owner(id)), Of: of,
					Kinds: plan.kinds[id]})
				continue
			}
			for _, rest := range ids[i:] {
				if !slices.Contains(plan.skip, rest) {
					notRetired = append(notRetired, rest)
				}
			}
		}
		if failure != nil {
			break
		}
	}
	moved := errors.As(failure, new(joinedElsewhereError))
	if failure != nil && moved && len(retired)+len(hidden) == 0 {
		return "", fmt.Errorf("%w: nothing retired. The correction is queued as %s: do not call memory_credit again for these memories", failure, note)
	}
	if failure != nil && local && len(retired)+len(hidden) == 0 {
		return "", fmt.Errorf("%w: nothing retired (backsight doctor). The correction is already stored as %s: do not call memory_credit again for these memories", failure, note)
	}
	if failure != nil && len(retired)+len(hidden) == 0 {
		var lines []string
		for _, id := range notRetired {
			lines = append(lines, instructions.NotRetiredLine(safeProject(owner(id)), id, "the server refused it", true))
		}
		return "", fmt.Errorf("the server refused the retirement (%w): nothing retired. The correction is already stored as %s: do not call memory_credit again for these memories; the user can retire them from a terminal; %s\n%s",
			failure, note, printLines(lines), strings.Join(lines, "\n"))
	}
	// Counts and enums only, as the answer decided them.
	switch {
	case failure != nil:
		d.tw.Emit(telemetry.Retire{Action: "partly", IDs: len(retired)})
	case len(retired) > 0:
		d.tw.Emit(telemetry.Retire{Action: "retired", IDs: len(retired)})
	}
	if len(hidden) > 0 {
		d.tw.Emit(telemetry.Retire{Action: "hidden", IDs: len(hidden)})
	}
	var b strings.Builder
	switch {
	case local && !moved:
		fmt.Fprintf(&b, "%s The rest was not sent: %v. Correction stored: %s.\n", creditPartlyPrefix, failure, note)
	case moved:
		fmt.Fprintf(&b, "%s This PC joined another server since this session started (restart %s: its memory tools then use that server). Correction stored: %s.\n", creditPartlyPrefix, d.harnessOf().Name(), note)
	case failure != nil:
		fmt.Fprintf(&b, "%s The server refused a retirement (%v). Correction stored: %s.\n", creditPartlyPrefix, failure, note)
	case len(retired) > 0:
		fmt.Fprintf(&b, "%s Correction stored: %s.\n", creditRetiredPrefix, note)
	default:
		fmt.Fprintf(&b, "%s Correction stored: %s.\n", creditHiddenPrefix, note)
	}
	if len(retired) > 0 {
		b.WriteString("Invalidated on the server: " + strings.Join(retired, ", ") + "\n")
	}
	var empty, unread []string
	for _, id := range hidden {
		if slices.Contains(plan.unread, id) {
			unread = append(unread, id)
		} else {
			empty = append(empty, id)
		}
	}
	if len(empty) > 0 {
		b.WriteString("Hidden on this machine (the server lists no facts to retire): " + strings.Join(empty, ", ") + "\n")
	}
	if len(unread) > 0 {
		b.WriteString("Hidden on this machine only (the server could not be read; the user can retire them on the server from a terminal: backsight forget <id>): ")
		for i, id := range unread {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("backsight forget " + id)
		}
		b.WriteString("\n")
	}
	if len(plan.skip) > 0 {
		b.WriteString("Observations retired through the facts named: " + strings.Join(plan.skip, ", ") + "\n")
	}
	switch {
	case len(notRetired) > 0 && moved:
		b.WriteString("Not retired (this PC no longer writes to that server): " + strings.Join(notRetired, ", ") + "\n")
	case len(notRetired) > 0:
		b.WriteString("Not retired (the user can retire them from a terminal: backsight forget <id>): " + strings.Join(notRetired, ", ") + "\n")
	}
	// The lines to print, in id order: one per memory the call names.
	notReason, retireCmd := "the server refused a retirement", true
	switch {
	case moved:
		notReason, retireCmd = "this PC joined another server since this session started", false
	case local:
		notReason = "not sent from this PC (backsight doctor)"
	}
	var lines []string
	for _, id := range ids {
		p := safeProject(owner(id))
		kind, updated := plan.updated[id]
		switch {
		case slices.Contains(retired, id) && updated:
			lines = append(lines, instructions.UpdatedRetiredLine(p, kind, id))
		case slices.Contains(retired, id):
			lines = append(lines, instructions.RetiredLine(verdict, p, id))
		case slices.Contains(hidden, id):
			lines = append(lines, instructions.HiddenLine(verdict, p, id, slices.Contains(plan.unread, id)))
		case slices.Contains(notRetired, id):
			lines = append(lines, instructions.NotRetiredLine(p, id, notReason, retireCmd))
		}
	}
	if len(lines) > 0 {
		b.WriteString(printLines(lines) + "\n" + strings.Join(lines, "\n"))
	}
	return b.String(), nil
}

// joinedElsewhereError: connect moved this PC to another server since this
// memory server loaded its config (retain.ErrStartedOver, said for the
// agent); tool is the coding tool to restart, by its name.
type joinedElsewhereError struct{ tool string }

func (e joinedElsewhereError) Error() string {
	return "this PC joined another server since this session started (restart " + e.tool + ": its memory tools then use that server)"
}

// joinedElsewhere is a failed sends gate, as a memory tool says it.
func (d mcpDeps) joinedElsewhere(err error) error {
	if errors.Is(err, retain.ErrStartedOver) {
		return joinedElsewhereError{tool: d.harnessOf().Name()}
	}
	return fmt.Errorf("cannot read this PC's sends generation (%w)", err)
}

// invalidationReason is "<verdict>: <evidence> → <correction>" on one
// line, cut to maxReason characters, then the note it comes with.
func invalidationReason(verdict, evidence, correction, note string) string {
	return clip(singleLine(verdict+": "+evidence+" → "+correction), maxReason) + " (" + note + ")"
}

// singleLine is s with its newlines and control characters collapsed into
// single spaces.
func singleLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// journal appends a retire or hide e for the session this server belongs
// to, under its current turn (the hooks' pointer; the agent stays empty),
// under the ledger lock; a failure is logged, never fails the call.
func (d mcpDeps) journal(live session.Live, e feedback.Event) {
	dir := d.dirs.FeedbackDir()
	if t, ok := feedback.CurrentTurn(dir, live.SessionID); ok {
		e.Turn = t.ID
	}
	j := feedback.NewJournal(dir, feedback.Common{Session: live.SessionID, Project: live.Project, Binary: buildinfo.Version, V: instructions.Version, Client: d.harnessOf().ID()})
	if err := j.AppendFolded(e); err != nil {
		d.tw.Emit(telemetry.FeedbackError(telemetry.FeedbackReasonJournalWrite))
	}
}

// storedFact is a memory a memory_store answer of the session showed:
// the note that store queued and its kind (the store shows line, empty on
// lines older than decision 0096 §5).
type storedFact struct{ note, kind string }

// storeShown is each memory a memory_store answer showed in session (the
// latest store wins), and each fact a Sources answer listed for one of
// them: the stored fact replaces the observation's facts as much as the
// observation.
func storeShown(events []feedback.Event, session string) map[string]storedFact {
	out := map[string]storedFact{}
	for _, e := range events {
		if e.Kind == "shows" && e.Session == session && e.Path == feedback.PathStore {
			for _, it := range e.Items {
				out[it.ID] = storedFact{note: e.Note, kind: e.NoteKind}
			}
		}
	}
	for _, e := range events {
		if e.Kind == "shows" && e.Session == session && e.Path == feedback.PathSources {
			for _, it := range e.Items {
				if f, ok := out[it.Of]; ok && it.Of != "" {
					if _, own := out[it.ID]; !own {
						out[it.ID] = f
					}
				}
			}
		}
	}
	return out
}

// storedEvidence is the evidence the binary writes for a verdict that
// gives none (decision 0096 §5, a deliberate relaxation of 0074's guard):
// the stored fact is the evidence, so every id must be one a memory_store
// answer of the session showed; ok false otherwise.
func storedEvidence(ids []string, stored map[string]storedFact) (string, bool) {
	var notes []string
	for _, id := range ids {
		f, ok := stored[id]
		if !ok {
			return "", false
		}
		if f.note != "" && !slices.Contains(notes, f.note) {
			notes = append(notes, f.note)
		}
	}
	ev := "replaced by a fact stored in this session"
	if len(notes) > 0 {
		ev += " (" + strings.Join(notes, ", ") + ")"
	}
	return clip(ev, maxEvidence), true
}

// beforeChars: the characters of the old text a correction keeps, the
// ellipsis included (decision 0096 §5).
const beforeChars = 160

// beforeClause is what a wrong or outdated correction gains for each
// memory it replaces (decision 0096 §5): the old text and its date,
// ` Before: "<text, one line, ≤ 160 characters>" (<date>).`, so the
// history survives the server's deletion of the observations drawn from
// it. Double quotes in the text become single ones, so the quote it sits
// in stays whole. The date is the event date, else the mention date
// marked as such, in this machine's zone; none when neither parses. A
// memory without text adds nothing.
func beforeClause(m hindsight.MemoryDetail) string {
	text := strings.ReplaceAll(singleLine(m.Text), `"`, "'")
	if text == "" {
		return ""
	}
	out := ` Before: "` + clip(text, beforeChars) + `"`
	if t, err := time.Parse(time.RFC3339Nano, m.OccurredStart); err == nil {
		out += " (" + t.Local().Format(time.DateOnly) + ")"
	} else if t, err := time.Parse(time.RFC3339Nano, m.MentionedAt); err == nil {
		out += " (mentioned " + t.Local().Format(time.DateOnly) + ")"
	}
	return out + "."
}

// reasonNoteRE: the correction note an invalidation reason ends with.
var reasonNoteRE = regexp.MustCompile(`\((note:[0-9a-f-]{36})\)$`)

// supersessionText is what memory_read adds to memory m (decision 0096
// §5): the correction notes that replaced it, from the server's
// invalidation reason and from this PC's journal, which a restore leaves
// (then marked restored since); the memories its own correction note
// replaced, from the document's replaces and from the journal; and an
// invalidated memory's reason. Nothing for a memory never superseded.
func supersessionText(m hindsight.MemoryDetail, s feedback.Supersession) string {
	var b strings.Builder
	retired := m.State == "invalidated"
	type link struct{ note, verdict string }
	var by []link
	add := func(note, verdict string) {
		for _, l := range by {
			if l.note == note {
				return
			}
		}
		by = append(by, link{note, verdict})
	}
	if retired {
		if g := reasonNoteRE.FindStringSubmatch(m.InvalidationReason); g != nil {
			verdict, _, _ := strings.Cut(m.InvalidationReason, ":")
			add(g[1], verdict)
		}
	}
	for _, e := range s.By {
		add(e.Note, e.Verdict)
	}
	for _, l := range by {
		what := l.verdict
		if !retired {
			what += ", restored since"
		}
		fmt.Fprintf(&b, "replaced by: %s (%s)\n", l.note, strings.TrimPrefix(what, ", "))
	}
	var replaced []string
	if m.Metadata != nil {
		for _, id := range strings.Split(m.Metadata.Replaces, ",") {
			if id = strings.TrimSpace(id); id != "" && !slices.Contains(replaced, id) {
				replaced = append(replaced, id)
			}
		}
	}
	for _, id := range s.Replaced {
		if !slices.Contains(replaced, id) {
			replaced = append(replaced, id)
		}
	}
	if len(replaced) > 0 {
		b.WriteString("replaces: " + strings.Join(replaced, ", ") + "\n")
	}
	if retired && m.InvalidationReason != "" {
		b.WriteString("reason: " + singleLine(m.InvalidationReason) + "\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n" + b.String()
}

// readWithLinks is memory_read's and backsight read's text of m: readText
// and its supersession links, the journal of this PC read for them (a
// journal that cannot be read gives the server's alone).
func readWithLinks(d paths.Dirs, m hindsight.MemoryDetail) string {
	doc := ""
	if strings.HasPrefix(m.DocumentID, "note:") {
		doc = m.DocumentID
	}
	s, _ := feedback.Supersessions(d.FeedbackDir(), m.ID, doc)
	return readText(m) + supersessionText(m, s)
}
