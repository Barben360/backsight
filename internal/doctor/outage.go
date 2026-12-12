package doctor

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/stats"
)

// After an extraction outage (issue 403): the bank check names the failed
// operations by type and ages each type out 7 days after its latest
// failure, and replace-unconfirmed counts, with no window, the sessions
// of this PC a failure left missing from memory until each is sent again
// or dismissed.

// failedOps are the bank's failed operations, the newest first; complete
// is false when the server lists more than were read (the oldest left
// out).
type failedOps struct {
	ops      []hindsight.Operation
	complete bool
}

// failedAge: a type of failed operation warns this long after its latest
// failure, the 7 days stats' server.queue counts; after that it is
// history, the count staying on the server.
const failedAge = 7 * 24 * time.Hour

// failedReadBudget and failedReadPages bound doctor's read of the failed
// operations (100 a page, the newest first): a run stays within the
// dashboard's cut on a bank with thousands of them. What was read when
// either ends is kept, as a partial read.
var failedReadBudget = 3 * time.Second

const failedReadPages = 20

// isRetain: an operation that extracts what a client sent.
func isRetain(typ string) bool { return strings.Contains(typ, "retain") }

func at(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// failedBank says what the bank's failed operations and consolidations
// are, in c: the operations by type and count, the retains as
// failedRetains says, the other types each warning until failedAge after
// their latest failure; and the failed consolidations, which the server
// never retries. It keeps the operations read in c.failed (nil when that
// read fails).
func failedBank(ctx context.Context, cl *hindsight.Client, bank string, st hindsight.BankStats, now time.Time, c *Check) {
	status := Info
	var details, fixes []string
	warn := func(s Status) {
		if s == Warn {
			status = Warn
		}
	}
	if st.FailedOperations > 0 {
		rctx, cancel := context.WithTimeout(ctx, failedReadBudget)
		ops, complete, err := cl.QueuedOperationsOf(rctx, bank, "failed", failedReadPages)
		cancel()
		var f *failedOps
		if err == nil || len(ops) > 0 {
			f = &failedOps{ops: ops, complete: complete && err == nil}
		}
		c.failed = f
		details = append(details, fmt.Sprintf("%d failed operations%s", st.FailedOperations, byType(f)))
		since := time.Time{} // the oldest failed retain listed
		latest := map[string]time.Time{}
		if f != nil {
			for _, op := range f.ops {
				typ := safeType(op.Type)
				if isRetain(op.Type) {
					if since.IsZero() || op.FinishedAt().Before(since) {
						since = op.FinishedAt()
					}
					continue
				}
				if op.FinishedAt().After(latest[typ]) {
					latest[typ] = op.FinishedAt()
				}
			}
		}
		s, detail, fix := failedRetains(ctx, cl, bank, now, since)
		switch {
		case detail != "":
			warn(s)
			details, fixes = append(details, detail), append(fixes, fix)
		case f == nil:
			// unread: what failed is not known, nor when
			warn(Warn)
			fixes = append(fixes, "open the Hindsight UI operations page to see why they failed")
		}
		for _, typ := range slices.Sorted(maps.Keys(latest)) {
			detail := "the last " + typ + " failed " + at(latest[typ])
			if end := latest[typ].Add(failedAge); now.Before(end) {
				warn(Warn)
				detail += "; this warning ends on " + at(end)
			} else {
				detail += " (more than 7 days ago)"
			}
			details = append(details, detail)
		}
		if len(latest) > 0 {
			fixes = append(fixes, "the Hindsight UI operations page says why each operation failed")
		}
	}
	if st.FailedConsolidation > 0 {
		// Hindsight 1.3.1 retries a consolidation a provider outage
		// failed a few times, then marks its facts failed for good; its
		// recover endpoint (the UI's Recover all) queues them again.
		warn(Warn)
		details = append(details, fmt.Sprintf("%d failed consolidations: facts the server gave up consolidating after its retries, so they are in no observation and recall does not find them; the server does not retry them", st.FailedConsolidation))
		fixes = append(fixes, "once the server's LLM works (backsight server llm check on its host), open the Hindsight UI's bank page, click the failed consolidations count, then Recover all: the server consolidates those facts again, at its LLM's cost")
	}
	if status == Warn || c.Status == OK {
		c.Status = status
	}
	c.Detail = strings.TrimPrefix(c.Detail+"; "+strings.Join(details, "; "), "; ")
	c.Fix = strings.TrimPrefix(c.Fix+"; "+strings.Join(fixes, "; "), "; ")
}

// byType is " (1751 retain, 1 consolidation)" for the operations read,
// the most frequent first ("" when unread); a cut list says so.
func byType(f *failedOps) string {
	if f == nil || len(f.ops) == 0 {
		return ""
	}
	n := map[string]int{}
	for _, op := range f.ops {
		n[safeType(op.Type)]++
	}
	types := slices.SortedFunc(maps.Keys(n), func(a, b string) int {
		if n[a] != n[b] {
			return n[b] - n[a]
		}
		return strings.Compare(a, b)
	})
	parts := make([]string, len(types))
	for i, t := range types {
		parts[i] = fmt.Sprintf("%d %s", n[t], t)
	}
	if !f.complete {
		return fmt.Sprintf(" (read in part, the newest %d: %s)", len(f.ops), strings.Join(parts, ", "))
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// safeType is an operation type as the server named it, printable.
func safeType(typ string) string {
	typ = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return '_'
		}
		return r
	}, typ)
	if typ == "" {
		return "unknown"
	}
	if r := []rune(typ); len(r) > 40 {
		return string(r[:40])
	}
	return typ
}

// failedRetains says whether the bank's failed retains fail now (the
// latest finished retain failed: what is sent meanwhile is lost unless
// jobs tick holds it) or failed in the past (a retain completed since),
// warning until failedAge after the last failure. since, the oldest
// failed retain listed (zero: unknown), dates the plan its fix names. Two
// small reads; "" when they fail or no retain failed.
func failedRetains(ctx context.Context, cl *hindsight.Client, bank string, now, since time.Time) (st Status, detail, fix string) {
	failed, anyFailed, err := cl.LatestOperation(ctx, bank, "failed", "retain")
	if err != nil || !anyFailed {
		return Info, "", ""
	}
	completed, anyCompleted, err := cl.LatestOperation(ctx, bank, "completed", "retain")
	if err != nil {
		return Info, "", ""
	}
	if !anyCompleted || failed.FinishedAt().After(completed.FinishedAt()) {
		return Warn, "the latest extraction failed (" + at(failed.FinishedAt()) + "), none succeeded since",
			"on the server's host, backsight server llm check names the cause; a rejected key: backsight secret set llm_api_key, then backsight server render and backsight server start"
	}
	// The first success after the failure, not the latest one (which moves
	// with every run); the latest stands when that read fails.
	again := completed
	if first, ok, err := cl.FirstOperationAfter(ctx, bank, "completed", "retain", failed.FinishedAt()); err == nil && ok {
		again = first
	}
	detail = "the last extraction failed " + at(failed.FinishedAt()) + ", they succeed again since " + at(again.FinishedAt())
	plan := "backsight retain resend-failed --plan"
	if !since.IsZero() {
		plan += " --since " + since.UTC().Format("2006-01-02")
	}
	fix = "the sessions sent while extraction failed may be missing from memory: " + plan + " lists those of this PC to send again whole (doctor's replace-unconfirmed check counts them)"
	if end := failed.FinishedAt().Add(failedAge); now.Before(end) {
		return Warn, detail + "; this warning ends on " + at(end), fix
	}
	return Info, detail + " (more than 7 days ago)", fix
}

// unconfirmedListed: the sessions checkReplaceUnconfirmed names.
const unconfirmedListed = 5

// checkReplaceUnconfirmed counts the sessions of this PC a failed send
// left missing from memory, with no window: those the server's failed
// retains (failed, as the bank check read them; nil: unread) or this PC's
// given-up parts (replace_unconfirmed telemetry, every month kept) name,
// that this PC can still send again and that were neither sent again nor
// dismissed since (retain.Unrecovered). It warns until none is left,
// naming the oldest few and the --since that reaches them all.
func checkReplaceUnconfirmed(d paths.Dirs, failed *failedOps, now time.Time) Check {
	c := Check{ID: "replace-unconfirmed", Status: OK, Summary: "no session of this PC left missing from memory by a failed send"}
	ev, err := stats.LoadEvent(d.TelemetryDir(), "replace_unconfirmed", now)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "telemetry unreadable", err.Error()
		return c
	}
	var ops []hindsight.Operation
	if failed != nil {
		ops = failed.ops
	}
	named, _, _ := retain.NamedFailures(ops, ev, time.Time{})
	left, err := retain.Unrecovered(d, named)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "the record of the sessions sent again or dismissed is unreadable", err.Error()
		return c
	}
	var notes []string
	switch {
	case failed == nil:
		notes = append(notes, "the server's failed retains were not read: only the parts this PC gave up are counted")
	case !failed.complete:
		notes = append(notes, fmt.Sprintf("the server's failed operations were read in part, the newest %d: sessions of older ones are not counted", len(failed.ops)))
	}
	if len(left) == 0 {
		if len(notes) > 0 {
			c.Summary += " (" + notes[0] + ")"
		}
		return c
	}
	since := left[0].At.UTC().Format("2006-01-02")
	c.Status = Warn
	c.Summary = fmt.Sprintf("%d session(s) of this PC had a send fail on the server, neither sent again nor dismissed since: some of their turns may be missing from memory", len(left))
	c.Detail = strings.Join(append([]string{"since " + since + ": " + sessionNames(left)}, notes...), "; ")
	c.Fix = "backsight retain resend-failed --plan --since " + since + " lists them, with what sending each again whole costs; one that cannot go: backsight retain resend-failed --since " + since + " --session <id> --dismiss (backsight guide troubleshooting#doctor-a-session-part-was-never-confirmed)"
	return c
}

// sessionNames names the oldest sessions of left (unconfirmedListed) by
// their first 8 characters, what --session takes.
func sessionNames(left []retain.Failure) string {
	names := make([]string, 0, unconfirmedListed+1)
	for i, f := range left {
		if i == unconfirmedListed {
			names = append(names, "…")
			break
		}
		session := f.Session
		if len(session) > 8 {
			session = session[:8]
		}
		names = append(names, session)
	}
	return strings.Join(names, ", ")
}

// checkResyncHeld names the sessions of this PC whose turns of a
// directory removed since a flush held back (retain.GoneHeld: nothing
// shows they were not kept out of memory when they ran), that this PC can
// still send again and that were neither sent again nor dismissed since
// (retain.Unrecovered): the user decides where they go, or dismisses
// them.
func checkResyncHeld(d paths.Dirs) Check {
	c := Check{ID: "resync-held", Status: OK, Summary: "no session of this PC holds back turns of a removed directory"}
	held, err := retain.GoneHeld(d.State)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "the record of the sessions held back is unreadable", err.Error()
		return c
	}
	left, err := retain.Unrecovered(d, held)
	if err != nil {
		c.Status, c.Summary, c.Detail = Warn, "the record of the sessions sent again or dismissed is unreadable", err.Error()
		return c
	}
	if len(left) == 0 {
		return c
	}
	since := left[0].At.UTC().Format("2006-01-02")
	c.Status = Warn
	c.Summary = fmt.Sprintf("%d session(s) of this PC hold back turns of a directory removed since: this PC cannot tell whether they were kept out of memory when they ran", len(left))
	c.Detail = "since " + since + ": " + sessionNames(left)
	c.Fix = "backsight retain resend-failed --plan --since " + since + " lists them; to leave the held turns out of memory for good: backsight retain resend-failed --since " + since + " --session <id> --dismiss; to send them under today's rules (refused while their project is kept out of memory; turns never sent go alone and nothing is deleted, a session whose parts also failed on the server is sent again whole): backsight retain resend-failed --since " + since + " --session <id> --release-held, or every session held at once: backsight retain resend-failed --since " + since + " --release-held --all (--dir <path> for the turns of one directory; --plan lists what would go) (backsight guide troubleshooting#doctor-a-session-holds-back-turns-of-a-removed-directory)"
	return c
}
