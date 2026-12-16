// Package staleref finds, in a memory's text, the GitHub pull requests and
// issues it names and whether it says they are still open: the facts that
// go stale as soon as the item is merged or closed (issue 331). Words
// only, no network: the caller checks the refs against GitHub.
package staleref

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Ref is a pull request or issue a text names: Owner and Repo (lower case)
// from a GitHub URL or an owner/repo#N, else bare (PR #N), with the word
// just before it when that word may be a repository's name (Qualifier,
// lower case: "backsight" in "backsight PR #189").
type Ref struct {
	Owner, Repo string
	Qualifier   string
	Number      int
}

// Bare is a ref with no owner and repository.
func (r Ref) Bare() bool { return r.Repo == "" }

var (
	urlRef  = regexp.MustCompile(`https?://github\.com/([A-Za-z0-9][\w.-]*)/([\w.-]+?)/(?:pull|issues)/(\d+)\b`)
	slugRef = regexp.MustCompile(`\b([A-Za-z0-9][\w.-]*)/([\w.-]+)#(\d+)\b`)
	bareRef = regexp.MustCompile(`(?i)(?:\b([a-z][\w.-]*)[ \t]+)?\b(?:PR|pull request|issue)[ \t]*(#?)(\d+)\b`)
	// unitAfter: a number that counts something ("PR 3 days ago", "issue
	// 2 of the plan") is no ref.
	unitAfter = regexp.MustCompile(`(?i)^[ \t]*(?:%|(?:days?|weeks?|hours?|minutes?|months?|years?|times?|of|percent)\b)`)
	// sentenceEnd ends a sentence or a clause: a claim and the ref it is
	// about sit between two of them.
	sentenceEnd = regexp.MustCompile(`[.;!?]+(?:\s+|$)|\s+\|\s+|\n+`)
	// followUp starts a sentence that goes on about the ref the sentence
	// before names ("PR 318 implements X. It was ready to merge").
	followUp = regexp.MustCompile(`(?i)^\s*(?:it|the (?:PR|pull request|issue)|this (?:PR|pull request|issue)|that (?:PR|pull request|issue))\b`)
)

// notQualifier: words that come before "PR #N" without naming a repository.
var notQualifier = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "for": true, "its": true, "this": true, "that": true, "and": true,
	"or": true, "to": true, "in": true, "on": true, "by": true, "with": true, "from": true, "as": true, "is": true,
	"was": true, "his": true, "her": true, "their": true, "your": true, "my": true, "our": true, "same": true,
	"new": true, "draft": true, "open": true, "merged": true, "closed": true, "fix": true, "via": true, "see": true,
	"then": true, "after": true, "before": true, "into": true, "each": true, "every": true, "one": true, "which": true,
}

// sentences are text's sentences and clauses, as [start, end) offsets.
func sentences(text string) [][2]int {
	var out [][2]int
	from := 0
	for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
		if m[0] > from {
			out = append(out, [2]int{from, m[0]})
		}
		from = m[1]
	}
	if from < len(text) {
		out = append(out, [2]int{from, len(text)})
	}
	return out
}

// Refs lists the pull requests and issues text names, in order, each
// once. A bare ref is a URL or owner/repo#N ref named again, and dropped,
// only when one with its number sits in the same sentence and the word
// before the bare ref names no other repository.
func Refs(text string) []Ref {
	type at struct {
		pos int
		ref Ref
	}
	sents := sentences(text)
	sentenceOf := func(pos int) int {
		for i, s := range sents {
			if pos >= s[0] && pos < s[1] {
				return i
			}
		}
		return -1
	}
	var found, full []at
	for _, re := range []*regexp.Regexp{urlRef, slugRef} {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			n, err := strconv.Atoi(text[m[6]:m[7]])
			if err != nil {
				continue
			}
			f := at{m[0], Ref{Owner: strings.ToLower(text[m[2]:m[3]]), Repo: strings.ToLower(text[m[4]:m[5]]), Number: n}}
			found, full = append(found, f), append(full, f)
		}
	}
	for _, m := range bareRef.FindAllStringSubmatchIndex(text, -1) {
		// "PR 2 for issue #149" (the second one): a single digit is a ref
		// only after "#"
		hash, digits := text[m[4]:m[5]], text[m[6]:m[7]]
		n, err := strconv.Atoi(digits)
		if err != nil || unitAfter.MatchString(text[m[1]:]) || hash == "" && len(digits) < 2 {
			continue
		}
		r := Ref{Number: n}
		if m[2] >= 0 {
			if q := strings.ToLower(text[m[2]:m[3]]); !notQualifier[q] {
				r.Qualifier = q
			}
		}
		pos := m[0]
		if m[2] >= 0 {
			pos = m[6] // the sentence of the number, not of a qualifier before a clause break
		}
		if slices.ContainsFunc(full, func(f at) bool {
			return f.ref.Number == n && sentenceOf(f.pos) == sentenceOf(pos) && (r.Qualifier == "" || r.Qualifier == f.ref.Repo)
		}) {
			continue
		}
		found = append(found, at{m[0], r})
	}
	slices.SortStableFunc(found, func(a, b at) int { return a.pos - b.pos })
	var out []Ref
	for _, f := range found {
		if !slices.Contains(out, f.ref) {
			out = append(out, f.ref)
		}
	}
	return out
}

var (
	// listRef is "issues 401 and 402", "PR #12, #13 & 14": the kind of
	// item once, then its numbers.
	listRef   = regexp.MustCompile(`(?i)(?:\b([a-z][\w.-]*)[ \t]+)?\b(?:PRs?|pull requests?|issues?)[ \t]+(#?\d+(?:[ \t]*(?:,[ \t]*(?:(?:and|or)[ \t]+)?|&[ \t]*|(?:and|or)[ \t]+)#?\d+)*)\b`)
	listedRef = regexp.MustCompile(`(#?)(\d+)`)
	// hashRef is a "#368" of its own: not a slug's, nor a "&#39;".
	hashRef = regexp.MustCompile(`(?i)(?:(?:^|[^\w.-])([a-z][\w.-]*)[ \t]+|^|[^\w/&#-])#(\d+)\b`)
)

// Mentions lists the numbers text gives that Refs does not read as a pull
// request or issue: the rest of a list ("issues 401 and 402") and a bare
// "#368", in order, each once. Looser than Refs, so only a reason to keep
// a memory, never one to judge it: such a number may be something else.
// Qualifier is the word before it, whatever that word is ("epic #386").
func Mentions(text string) []Ref {
	type at struct {
		pos int
		ref Ref
	}
	known := Refs(text)
	var found []at
	add := func(qualifier, hash, digits string, start, end int) {
		n, err := strconv.Atoi(digits)
		if err != nil || unitAfter.MatchString(text[end:]) || hash == "" && len(digits) < 2 ||
			slices.ContainsFunc(known, func(r Ref) bool { return r.Number == n }) ||
			slices.ContainsFunc(found, func(f at) bool { return f.ref.Number == n }) {
			return
		}
		if qualifier = strings.ToLower(qualifier); notQualifier[qualifier] {
			qualifier = ""
		}
		found = append(found, at{start, Ref{Qualifier: qualifier, Number: n}})
	}
	group := func(m []int, i int) string {
		if m[2*i] < 0 {
			return ""
		}
		return text[m[2*i]:m[2*i+1]]
	}
	for _, m := range listRef.FindAllStringSubmatchIndex(text, -1) {
		list := text[m[4]:m[5]]
		for _, d := range listedRef.FindAllStringSubmatchIndex(list, -1) {
			add(group(m, 1), list[d[2]:d[3]], list[d[4]:d[5]], m[4]+d[0], m[4]+d[1])
		}
	}
	for _, m := range hashRef.FindAllStringSubmatchIndex(text, -1) {
		add(group(m, 1), "#", group(m, 2), m[4], m[5])
	}
	slices.SortStableFunc(found, func(a, b at) int { return a.pos - b.pos })
	var out []Ref
	for _, f := range found {
		out = append(out, f.ref)
	}
	return out
}

var openClaims = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:is|are|still|remains?|stays?|kept|left)[ \t]+(?:[a-z]+[ \t]+)?open\b`),
	regexp.MustCompile(`(?i)\bnot[ \t]+(?:yet[ \t]+)?(?:been[ \t]+)?merged\b`),
	regexp.MustCompile(`(?i)\bunmerged\b`),
	regexp.MustCompile(`(?i)\bready to merge\b`),
	// "awaits the user's decision" (issue 368: the measurement found it
	// on items closed weeks before)
	regexp.MustCompile(`(?i)\bawait(?:s|ing)?[ \t]+(?:the user's[ \t]+|a[ \t]+|your[ \t]+|its[ \t]+)?(?:review|merge|approval|ci|decision)\b`),
	regexp.MustCompile(`(?i)\bpending[ \t]+(?:the user's[ \t]+|a[ \t]+|your[ \t]+)?(?:review|merge|approval|ci|decision)\b`),
}

var openSource = regexp.MustCompile(`(?i)^[ \t-]*source\b`)

// claimOf is whether a sentence holds one of claims ("open source" is
// none).
func claimOf(claims []*regexp.Regexp, s string) bool {
	for _, re := range claims {
		for _, m := range re.FindAllStringIndex(s, -1) {
			if !openSource.MatchString(s[m[1]:]) { // "is open source"
				return true
			}
		}
	}
	return false
}

// ClaimsOpen is whether text says a pull request or issue it names is not
// done yet (open, not merged, waiting for a review or a merge), in the
// sentence that names it or in the next one when that one goes on about
// it ("It was ready to merge"). A claim about something else in the same
// text ("the caching question is still open") does not count.
func ClaimsOpen(text string) bool {
	return claimsAbout(text, openClaims, func(sent string) bool { return len(Refs(sent)) > 0 })
}

// claimsAbout is whether a sentence of text holds one of claims and names
// an item (names), or goes on about the item the sentence before names.
func claimsAbout(text string, claims []*regexp.Regexp, names func(string) bool) bool {
	prevRef := false
	for _, s := range sentences(text) {
		sent := text[s[0]:s[1]]
		hasRef := names(sent)
		if claimOf(claims, sent) && (hasRef || prevRef && followUp.MatchString(sent)) {
			return true
		}
		prevRef = hasRef
	}
	return false
}

var unreleasedClaims = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bnot[ \t]+(?:yet[ \t]+)?(?:been[ \t]+)?(?:released|published|shipped)\b`),
	regexp.MustCompile(`(?i)\bunreleased\b`),
	regexp.MustCompile(`(?i)\bin[ \t]+no[ \t]+release\b`),
	regexp.MustCompile(`(?i)\bnot[ \t]+(?:yet[ \t]+)?in[ \t]+(?:a|any)[ \t]+(?:release|tag)\b`),
	regexp.MustCompile(`(?i)\b(?:await(?:s|ing)?|pending)[ \t]+(?:the[ \t]+|a[ \t]+|its[ \t]+)?(?:next[ \t]+)?(?:v\d+(?:\.\d+)*[ \t]+)?release\b`),
}

// ClaimsUnreleased is whether text says a pull request or a release it
// names is not released yet ("not yet released", "in no release",
// "unreleased", "awaits the v1.4 release"), in the sentence that names
// it (a pull request, an issue or a version tag) or in the next one when
// that one goes on about it.
func ClaimsUnreleased(text string) bool {
	return claimsAbout(text, unreleasedClaims, func(sent string) bool { return len(Refs(sent)) > 0 || len(Tags(sent)) > 0 })
}

var releasedClaims = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:was|were|been|is|are|got|later|then|since|now|finally|already)[ \t]+(?:released|published|shipped)\b`),
	regexp.MustCompile(`(?i)\b(?:released|published|shipped)[ \t]+(?:in|as|with)[ \t]+v\d`),
}

// SaysReleased is whether text also says the change was released since,
// not negated by the three words before ("has not been released"): such
// a fact holds its own update.
func SaysReleased(text string) bool { return saysAny(releasedClaims, text) }

var notPushedClaims = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bnot[ \t]+(?:yet[ \t]+)?(?:been[ \t]+)?pushed\b`),
	regexp.MustCompile(`(?i)\bunpushed\b`),
}

// ClaimsNotPushed is whether text says something (a branch, a commit) is
// not pushed: no remote tells it deterministically, so such a fact is
// never decided.
func ClaimsNotPushed(text string) bool {
	for _, re := range notPushedClaims {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// Tag is a version tag a text names ("v1.10.0", "v2.0.0-rc.1": a "v",
// then at least two numbers), with the word just before it when that
// word may be a repository's name (Qualifier, lower case).
type Tag struct {
	Name, Qualifier string
}

var tagRef = regexp.MustCompile(`(?i)(?:\b([a-z][\w.-]*)[ \t]+)?\b(v\d+(?:\.\d+)+(?:-[0-9a-z]+(?:\.[0-9a-z]+)*)?)\b`)

// notTagQualifier: words before a tag that name no repository.
var notTagQualifier = map[string]bool{"release": true, "version": true, "tag": true, "tagged": true, "until": true, "next": true, "latest": true}

// Tags lists the version tags text names, in order, each once.
func Tags(text string) []Tag {
	var out []Tag
	for _, m := range tagRef.FindAllStringSubmatchIndex(text, -1) {
		tg := Tag{Name: text[m[4]:m[5]]}
		if m[2] >= 0 {
			if q := strings.ToLower(text[m[2]:m[3]]); !notQualifier[q] && !notTagQualifier[q] {
				tg.Qualifier = q
			}
		}
		if !slices.ContainsFunc(out, func(o Tag) bool { return o.Name == tg.Name }) {
			out = append(out, tg)
		}
	}
	return out
}

// releaseWord names a release; versionContext ends the text before a tag
// cited as a point in time or a range ("since v1.8.0", "before release
// v2.0").
var (
	releaseWord    = regexp.MustCompile(`(?i)\b(?:releases?|released|releasing|publish(?:es|ed|ing)?|unreleased|unpublished)\b`)
	versionContext = regexp.MustCompile(`(?i)\b(?:since|after|before|until|from|in|on|to|than|vs|of|between)[ \t]+(?:(?:release|version|tag)[ \t]+)?$`)
	// releaseOf: "of" or "in" that names the release itself ("release of
	// v1.9.0", "in release v1.9.0"), no point in time
	releaseOf = regexp.MustCompile(`(?i)(?:\b(?:releases?|publication)[ \t]+(?:of|in)[ \t]+|\b(?:of|in)[ \t]+(?:the[ \t]+)?(?:release|tag)[ \t]+)$`)
)

// ReleaseTags lists the version tags text speaks of as releases, in
// order, each once: a tag in a sentence that names a release, or right
// after one that does ("Verify the latest release. Records show v1.4.0"),
// unless the words before it make it a point in time or a range ("a
// regression since v1.8.0"; "release of v1.9.0" and "in release v1.9.0"
// name the release). A tag cited as context in a sentence that also names
// a release still counts: words only. A tag cited otherwise is context, no item.
func ReleaseTags(text string) []Tag {
	var names []string
	prevRelease := false
	for _, s := range sentences(text) {
		sent := text[s[0]:s[1]]
		release := releaseWord.MatchString(sent)
		for _, m := range tagRef.FindAllStringSubmatchIndex(sent, -1) {
			before := sent[:m[4]]
			if (release || prevRelease) && (!versionContext.MatchString(before) || releaseOf.MatchString(before)) {
				names = append(names, sent[m[4]:m[5]])
			}
		}
		prevRelease = release
	}
	var out []Tag
	for _, tg := range Tags(text) {
		if slices.Contains(names, tg.Name) {
			out = append(out, tg)
		}
	}
	return out
}

// doneClaims say an item was merged, closed or delivered since. A verb
// may join the merge ("was applied and merged", "reviewed and
// squash-merged"): the match then starts at that verb or the word before
// it, so a negation before either ("has not been reviewed and merged")
// still reads as not done. "is superseded" needs no "by": a correction
// saying the note it replaces is superseded holds its own update.
var doneClaims = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:was|were|been|is|are|got|later|then|since|now|finally|already)[ \t]+(?:\w+ed[ \t]+and[ \t]+)?(?:squash-)?merged\b`),
	regexp.MustCompile(`(?i)\b(?:\w+ed[ \t]+and[ \t]+)?squash-merged\b`),
	regexp.MustCompile(`(?i)\bmerged[ \t]+(?:into|to)[ \t]+\w`),
	regexp.MustCompile(`(?i)\bmerged[ \t]+as[ \t]+(?:commit[ \t]+)?[0-9a-f]{7,}\b`),
	regexp.MustCompile(`(?i)\bno longer[ \t]+(?:an?[ \t]+)?open\b`),
	regexp.MustCompile(`(?i)\b(?:resolved|fixed|superseded|replaced)[ \t]+by\b`),
	regexp.MustCompile(`(?i)\b(?:was|were|been|is|are|now)[ \t]+superseded\b`),
	regexp.MustCompile(`(?i)\b(?:was|were|been|is|are|now|later)[ \t]+closed\b`),
	regexp.MustCompile(`(?i)\bclosed[ \t]+(?:by|as|on|via)\b`),
	regexp.MustCompile(`(?i)\bdelivered[ \t]+(?:by|in)\b`),
}

var negation = regexp.MustCompile(`(?i)(?:\b(?:not|never|nothing|no)\b|n't)`)

// SaysDone is whether text also says the item was merged, closed or
// delivered since, not negated by the three words before ("has not been
// merged", "nothing has been merged"): such a fact holds its own update.
func SaysDone(text string) bool { return saysAny(doneClaims, text) }

// saysAny is whether text holds one of claims not negated by the three
// words before it.
func saysAny(claims []*regexp.Regexp, text string) bool {
	for _, re := range claims {
		for _, m := range re.FindAllStringIndex(text, -1) {
			words := strings.Fields(text[:m[0]])
			if len(words) > 3 {
				words = words[len(words)-3:]
			}
			if !negation.MatchString(strings.Join(words, " ")) {
				return true
			}
		}
	}
	return false
}

// Names lists the projects of projects that text names as a whole word
// (a letter, digit, "_" or "-" on neither side), case-insensitive,
// sorted. Names starting with a dot (the transverse pool's) never count.
func Names(text string, projects []string) []string {
	lower := strings.ToLower(text)
	var out []string
	for _, p := range projects {
		lp := strings.ToLower(p)
		if lp == "" || strings.HasPrefix(lp, ".") || slices.Contains(out, lp) {
			continue
		}
		for i := 0; ; {
			j := strings.Index(lower[i:], lp)
			if j < 0 {
				break
			}
			start, end := i+j, i+j+len(lp)
			if !nameByte(lower, start-1) && !nameByte(lower, end) {
				out = append(out, lp)
				break
			}
			i = start + 1
		}
	}
	slices.Sort(out)
	return out
}

func nameByte(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	c := s[i]
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c >= 0x80
}
