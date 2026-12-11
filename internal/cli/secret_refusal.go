package cli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/telemetry"
)

// storedText is a text about to be stored, checked whole for secrets
// (decision 0102: refused, never masked).
type storedText struct {
	name string // in the refusal: "the text", "the evidence"
	text string // as it would be stored
	// given is what the caller gave, when it is not text: the lines named
	// are given's, and none is named when text has other lines.
	given string
	// advice is what to do about it, when not to rewrite the text.
	advice string
}

// The texts an agent writes itself, as a refusal names them.
const (
	noteText       = "the text"
	correctionText = "the correction"
	evidenceText   = "the evidence"
)

// maxSecretLines bounds the lines a refusal names for one kind.
const maxSecretLines = 5

// secretRefusal refuses t when a secret rule finds anything in it, naming
// the rule's kind and the line, and what to do. Never the span, what is
// around it or its length: the answer goes to a model and to transcripts.
// nil when nothing is found. One place for every text stored: a note, a
// correction, its evidence, the memory it replaces and the two joined.
func secretRefusal(t storedText) error {
	hits, kinds := redact.Find(t.text)
	if len(hits) == 0 {
		return nil
	}
	shift, known := lineShift(t)
	var parts []string
	for _, k := range kindsInOrder(hits) {
		if known {
			k += onLines(hits, k, shift)
		}
		parts = append(parts, k)
	}
	advice := t.advice
	if advice == "" {
		again := "call memory_credit again"
		if t.name == noteText {
			again = "store the note again"
		}
		// An agent told only to reword would store a real password in a
		// sentence, where no rule finds it.
		advice = "Take the value out, whatever it is: do not split, encode or reword it to pass this check. If it is a secret, leave it out: secrets never go to memory. " +
			"If it is not one (a test name, a public id), say what it refers to without writing it, then " + again
	}
	return &storeRefusal{reason: telemetry.StoreReasonSecret, secretKinds: kinds, err: &output.Error{Code: output.Usage,
		Message: fmt.Sprintf(retain.RefusedSecret, t.name, strings.Join(parts, ", "), advice)}}
}

// lineShift is how many lines given has before text's first one, and
// whether text's lines are given's from there on: not when they were
// joined into one.
func lineShift(t storedText) (int, bool) {
	if t.given == "" {
		return 0, true
	}
	body := strings.TrimLeftFunc(t.given, unicode.IsSpace)
	lead := t.given[:len(t.given)-len(body)]
	return strings.Count(lead, "\n"), strings.Count(strings.TrimSpace(body), "\n") == strings.Count(t.text, "\n")
}

// kindsInOrder is the kinds of hits, each once, by the first line each is
// on.
func kindsInOrder(hits []redact.Hit) []string {
	var out []string
	for _, h := range hits {
		if !slices.Contains(out, h.Kind) {
			out = append(out, h.Kind)
		}
	}
	return out
}

// onLines is " on line 3" or " on lines 1 and 3": kind's lines in hits,
// each once, moved by shift.
func onLines(hits []redact.Hit, kind string, shift int) string {
	var lines []string
	for _, h := range hits {
		if n := strconv.Itoa(h.Line + shift); h.Kind == kind && !slices.Contains(lines, n) {
			lines = append(lines, n)
		}
	}
	switch n := len(lines); {
	case n == 1:
		return " on line " + lines[0]
	case n > maxSecretLines:
		return " on lines " + strings.Join(lines[:maxSecretLines], ", ") + " and others"
	default:
		return " on lines " + strings.Join(lines[:n-1], ", ") + " and " + lines[n-1]
	}
}
