package index

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/harnessid"
	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/telemetry"
)

// No free text reaches the index. Four guards stand between a line's
// strings and a column:
//   - closed: a reason, status or kind that could carry text keeps one of
//     the values the code emits, else "other";
//   - shape: an enum-like value the code may extend (a hook, a job, a
//     language) keeps a short lower-case token, else "other", so a value
//     emitted tomorrow is not lost;
//   - name: a project, document, version or tool name keeps
//     valid UTF-8 of at most nameMax bytes without a control character,
//     else NULL;
//   - id: a session or memory id is a name without whitespace too.
// An empty string is no value: NULL.

// other replaces a value outside its closed set or shape.
const other = "other"

// nameMax bounds a name in bytes.
const nameMax = 256

var shapeRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

// sha256RE is a SHA-256 in lower-case hex.
var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sha256Value is s when it is a SHA-256 in lower-case hex, nil otherwise.
func sha256Value(s string) any {
	if !sha256RE.MatchString(s) {
		return nil
	}
	return s
}

// configKeyRE is a config value's key, dotted ("recall.min_score").
var configKeyRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}(\.[a-z][a-z0-9_]{0,47}){0,3}$`)

// The closed sets: every literal the emitters write today (internal/cli,
// internal/hook).
var (
	promptDecisions = []string{"recall", "skip"}
	promptReasons   = []string{"machine", "too_short", "same_topic", "gap", "budget", "topic_shift", "breaker", "maintenance", "first", "pointer"}
	promptEmpty     = []string{"error", "no_candidates", "below_floor", "all_seen", "capped"}
	detectors       = []string{"rule", "approval"}
	gateDecisions   = []string{"deny", "allow"}
	gateReasons     = []string{"searched", "already_gated", "no_search"}
	retainStatuses  = []string{"ok", "queued", "quarantined", "failed", "retry"}
	failureKinds    = []string{"panic", "fatal", "timeout", "killed", "exit", "invalid_output", "input_too_large", "spawn"}
	jobStatuses     = []string{"done", "skipped", "partial", "failed", "started"}
	feedbackReasons = []string{"journal_read", "journal_write", "turn_pointer", "settle", "shared_combine",
		"ledger_missing", "ledger_busy", "ledger_unreadable", "ledger_schema", "ledger_json", "ledger_export", "ledger_fold"}
	storeResults = []string{"saved", "updated", "refused"}
	// telemetry.StoreReasons
	storeReasons = []string{"kind", "empty", "write_off", "project", "no_project", "secret", "paused", "excluded",
		"no_session", "pause_open", "outbox", "server", "other"}
	secretKinds     = redact.Kinds()
	dashActions     = []string{"start", "stop"}
	verdicts        = []string{"used", "confirmed", "none", "wrong", "outdated", "invalid"}
	checkOutcomes   = []string{"declared", "blocked", "undeclared", "check_skipped", "no_shows"}
	blockOutcomes   = []string{"used", "confirmed", "corrected", "none", "refused"}
	retireActions   = []string{"retired", "partly", "hidden", "sources"}
	replyKinds      = []string{"exact", "free", "empty"}
	creditSources   = []string{"tool", "citation"}
	briefingSources = []string{"observations", "raw", "empty"}
	liveKinds       = []string{"record", "stale", "none"}
	// attribution.Source* and retain.SourceExcluded: evidence+mention
	// does not have the shape, so the set is closed.
	attributionSources = []string{"evidence", "mention", "evidence+mention", "continuity", "cwd", "none", "excluded"}
)

// payloadAllow lists, per kind without a table of its own, the fields its
// events row keeps; every other field is dropped (default deny). Never an
// error, a reason or anything that could hold text.
var payloadAllow = map[string][]string{"failure_recall": {"decision", "ms"}, "import": {"action", "files"}}

// closedValue is s when set holds it, other when not, nil when empty.
func closedValue(s string, set []string) any {
	switch {
	case s == "":
		return nil
	case slices.Contains(set, s):
		return s
	}
	return other
}

// storeReason is a store event's reason (storeReasons), a secret refusal's
// with the kinds found: "secret:github_token,high_entropy", each once,
// sorted, other for one the detector does not have; "secret" alone for a
// line written before they were recorded. One column holds both, so that
// the kinds needed no migration (decision 0102).
func storeReason(reason string, kinds []string) any {
	if reason != telemetry.StoreReasonSecret || len(kinds) == 0 {
		return closedValue(reason, storeReasons)
	}
	out := make([]string, len(kinds))
	for i, k := range kinds {
		out[i] = other
		if slices.Contains(secretKinds, k) {
			out[i] = k
		}
	}
	slices.Sort(out)
	return reason + ":" + strings.Join(slices.Compact(out), ",")
}

// sourceValue is a journal item's memory source when it is one the binary
// writes (feedback.ValidSource), other when not, nil when empty.
func sourceValue(s string) any {
	switch {
	case s == "":
		return nil
	case feedback.ValidSource(s):
		return s
	}
	return other
}

// kindsValue is a journal item's or retirement's memory kinds when they
// have the shape the binary writes (feedback.ValidKinds), other when not,
// nil when empty (unknown).
func kindsValue(s string) any {
	switch {
	case s == "":
		return nil
	case feedback.ValidKinds(s):
		return s
	}
	return other
}

func shapeOK(s string) bool { return shapeRE.MatchString(s) }

// shapeValue is s when it has the enum shape, other when not, nil when
// empty.
func shapeValue(s string) any {
	switch {
	case s == "":
		return nil
	case shapeOK(s):
		return s
	}
	return other
}

// clientValue is a line's client: the shape guard (a tool this binary does
// not know keeps its id, as it may be a later binary's), and claude-code
// when the line has none, as every line written before the field came from
// Claude Code.
func clientValue(s string) any {
	if s == "" {
		return harnessid.ClaudeCode
	}
	return shapeValue(s)
}

func nameOK(s string) bool {
	if s == "" || len(s) > nameMax || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}

// idOK: a name without whitespace, for a session or memory id (never
// prose). A project, document or tool name may hold spaces: nameOK.
func idOK(s string) bool {
	return nameOK(s) && !strings.ContainsFunc(s, unicode.IsSpace)
}

// idValue is s when it is an id, nil otherwise.
func idValue(s string) any {
	if !idOK(s) {
		return nil
	}
	return s
}

// nameValue is s when it is a valid name, nil otherwise.
func nameValue(s string) any {
	if !nameOK(s) {
		return nil
	}
	return s
}

// flagsValue is the flags, each a shape or other, sorted and comma-joined;
// nil when there are none.
func flagsValue(flags []string) any {
	if len(flags) == 0 {
		return nil
	}
	out := make([]string, len(flags))
	for i, f := range flags {
		if shapeOK(f) {
			out[i] = f
		} else {
			out[i] = other
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}
