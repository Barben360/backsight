package cli

import (
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/state"
)

// The briefing page as served (decision 0096 §6): the page writes Open
// items and In force, the client lists Recent itself and drops the open
// items GitHub contradicts (jobs tick's check); each section is cut at
// its last whole line within its budget, the room Open items and Recent
// leave going to In force, all within briefingModelChars.
const (
	briefingOpenChars   = 400
	briefingRecentChars = 400
	// briefingRecentItems: the project's most recent observations listed;
	// briefingRecentText: the most characters of each one's text.
	briefingRecentItems = 3
	briefingRecentText  = 100
	// pageLineExtra: what a line costs beside its text, "> " and its line
	// break.
	pageLineExtra = 3
	// pageCutMark ends a section cut short.
	pageCutMark = "…"
)

// pageParts are a page's sections, each line as the page wrote it
// (headings flattened, empty lines dropped), headings excluded.
type pageParts struct {
	open    []string
	inForce []string
	// inForceHeading: the page headed its rules; lines before any heading
	// and under a heading of its own go with them, without one.
	inForceHeading bool
}

// pageLine is a page's line as shown: heading marks and spaces around
// trimmed.
func pageLine(line string) string { return strings.TrimSpace(strings.TrimLeft(line, "# ")) }

// pageHeading names the section a line heads ("open items", "recent",
// "in force"), "" when it heads none: a line with nothing but the name,
// in any case, bold or followed by a colon or a parenthesis.
func pageHeading(line string) string {
	h := strings.ToLower(strings.TrimSpace(strings.Trim(line, "*_ ")))
	h = strings.TrimSpace(strings.TrimSuffix(strings.Trim(h, "*_ "), ":"))
	for _, name := range []string{"open items", "recent", "in force"} {
		if h == name || strings.HasPrefix(h, name+" (") {
			return name
		}
	}
	return ""
}

// splitPage sorts the page's lines by section. The page's own Recent is
// left out: the client lists the recent memories, by date.
func splitPage(content string) pageParts {
	var p pageParts
	section := ""
	for _, raw := range strings.Split(content, "\n") {
		line := pageLine(raw)
		if line == "" {
			continue
		}
		if h := pageHeading(line); h != "" {
			section = h
			if h == "in force" {
				p.inForceHeading = true
			}
			continue
		}
		switch section {
		case "open items":
			p.open = append(p.open, line)
		case "recent":
		default:
			p.inForce = append(p.inForce, line)
		}
	}
	return p
}

// pageCost is what a line takes of its section's budget.
func pageCost(line string) int { return len([]rune(line)) + pageLineExtra }

// fitSection keeps the lines of a section that fit budget with its
// heading ("" none), cut at the last whole line with the cut mark; a first
// line longer than the whole budget is clipped instead when the room is
// worth it. A section left with no line is left out, heading included
// (nil, 0). kept counts the lines of lines kept.
func fitSection(heading string, lines []string, budget int) (out []string, used, kept int) {
	if heading != "" {
		used = pageCost(heading)
	}
	var body []string
	cut := false
	for i, l := range lines {
		if used+pageCost(l) <= budget {
			body, used = append(body, l), used+pageCost(l)
			continue
		}
		if i == 0 { // a page written as one long line: clipped, its own mark
			if room := budget - used - pageLineExtra; room > 60 {
				c := clip(l, room)
				body, used = append(body, c), used+pageCost(c)
			}
			break
		}
		cut = true
		break
	}
	for cut && len(body) > 0 && used+pageCost(pageCutMark) > budget {
		used -= pageCost(body[len(body)-1])
		body = body[:len(body)-1]
	}
	if kept = len(body); kept == 0 {
		return nil, 0, 0
	}
	if cut {
		body, used = append(body, pageCutMark), used+pageCost(pageCutMark)
	}
	if heading != "" {
		out = append(out, heading)
	}
	return append(out, body...), used, kept
}

// openItems are the page's open items as the hook serves them, with their
// heading: the lines jobs tick found contradicted on every item they name
// dropped, when its check is of this refresh of the page; otherwise all of
// them, as not yet checked, or under the plain heading when no check will
// come (the check off, or its last run found gh missing or logged out).
// No network: the tick asked GitHub.
func (h *hookEnv) openItems(refreshed string, lines []string) (string, []string) {
	rec, ok := state.LoadBriefingCheck(h.dirs, briefingModelID(h.project))
	if !ok || rec.RefreshedAt == "" || rec.RefreshedAt != refreshed {
		if !h.statesCheckRuns() {
			return instructions.BriefingOpenItems, lines
		}
		return instructions.BriefingOpenItemsUnchecked, lines
	}
	var kept []string
	for _, l := range lines {
		if !rec.Dropped(state.BriefingLineKey(l)) {
			kept = append(kept, l)
		}
	}
	return instructions.BriefingOpenItemsChecked(rec.At.Local().Format("2006-01-02"), len(lines)-len(kept)), kept
}

// statesCheckRuns: jobs tick will check the open items, as far as this
// machine knows: the check is on and its last run did not find gh
// missing or logged out.
func (h *hookEnv) statesCheckRuns() bool {
	if m := h.cfg.Feedback.StatesCheck; m != "list" && m != "retire" {
		return false
	}
	last, ok := state.LoadStatesCheck(h.dirs)
	return !ok || (last.Status != "no_gh" && last.Status != "gh_logged_out")
}

// recentLines are the Recent section's lines, the project's most recent
// observations (newest first), each with its tag and its date, its text
// cut to fit three lines in the section's budget, at most
// briefingRecentText; and the memories they show.
func recentLines(project string, mems []hindsight.Memory, at time.Time) ([]string, []session.Injection) {
	mems = mems[:min(len(mems), briefingRecentItems)]
	if len(mems) == 0 {
		return nil, nil
	}
	share := (briefingRecentChars - pageCost(instructions.BriefingRecentHeading)) / len(mems)
	lines := make([]string, 0, len(mems))
	items := make([]session.Injection, 0, len(mems))
	for _, m := range mems {
		date, mentioned, updated := listedDate(m)
		src := listedSource(m)
		tag, when := memoryTag(project, src, m.ID)+" ", dated(recall.DateLabelAs(date, dateWord(mentioned, updated), at))
		room := min(briefingRecentText, share-pageLineExtra-len([]rune("- "+tag+when)))
		lines = append(lines, "- "+tag+clip(m.Text, max(room, 20))+when)
		items = append(items, session.Injection{ID: m.ID, Text: m.Text, Project: project, Source: src, Scope: "project", Prompt: 0, Rule: "briefing", At: at,
			Date: date, Mentioned: mentioned, Updated: updated})
	}
	return lines, items
}

// listedDate is the date a listed memory shows (0096 §7), a listing
// carrying no source facts: its own event date; else its mention date,
// mentioned; else when the server last wrote it, updated.
func listedDate(m hindsight.Memory) (date time.Time, mentioned, updated bool) {
	if date, mentioned = recall.EventDate(hindsight.ServerTime(m.OccurredStart), time.Time{}, m.MentionedAt); date.IsZero() && !m.UpdatedAt.IsZero() {
		return m.UpdatedAt, false, true
	}
	return date, mentioned, false
}

// dateWord is the word before a shown date that is not an event date.
func dateWord(mentioned, updated bool) string {
	switch {
	case updated:
		return "updated"
	case mentioned:
		return "mentioned"
	}
	return ""
}

// inForceOf says what a page's In force kept of the rules it wrote after
// the size cut (decision 0100 §3): every one, some, none, or there were
// none.
func inForceOf(written, kept int) string {
	switch {
	case written == 0:
		return feedback.InForceNone
	case kept == 0:
		return feedback.InForceDropped
	case kept < written:
		return feedback.InForceCut
	}
	return feedback.InForceKept
}

// assembledPage is a page as assemblePage serves it: its text after its
// header line, the memories its Recent shows, and what its In force kept
// (inForceOf) with how many rules.
type assembledPage struct {
	body    string
	items   []session.Injection
	inForce string
	rules   int
}

// assemblePage is the page's text after its header line: its sections in
// their budgets, each line quoted; the memories its Recent shows; and
// what its In force kept.
func (h *hookEnv) assemblePage(content, refreshed string, recent []hindsight.Memory) assembledPage {
	p := splitPage(content)
	openHeading, open := h.openItems(refreshed, p.open)
	o, oUsed, _ := fitSection(openHeading, open, briefingOpenChars)
	rl, items := recentLines(h.project, recent, now())
	r, rUsed, rKept := fitSection(instructions.BriefingRecentHeading, rl, briefingRecentChars)
	inForceHeading := ""
	if p.inForceHeading {
		inForceHeading = instructions.BriefingInForceHeading
	}
	f, _, fKept := fitSection(inForceHeading, p.inForce, briefingModelChars-oUsed-rUsed)
	var b strings.Builder
	for _, sec := range [][]string{o, r, f} {
		for _, l := range sec {
			b.WriteString("> " + l + "\n")
		}
	}
	inForce := inForceOf(len(p.inForce), fKept)
	if inForce == feedback.InForceKept && f[len(f)-1] != p.inForce[fKept-1] {
		inForce = feedback.InForceCut // its only rule, clipped to the room left
	}
	return assembledPage{body: b.String(), items: items[:rKept], inForce: inForce, rules: fKept}
}
