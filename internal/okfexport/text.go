package okfexport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/Barben360/backsight/internal/redact"
)

// A memory's text can quote anything a session read: these functions are
// what stands between it and the export's structure (decision 0101 §7).

// clean drops what a reader does not see: invalid UTF-8, control
// characters, and the format characters (zero-width ones, byte order marks,
// the marks that set or embed a text direction). Kept: the two joiners,
// which emoji and some scripts need, and the format characters that are
// seen. Line breaks become "\n" and tabs spaces.
func clean(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n", "\t", " ").Replace(s)
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || isJoiner(r) || unicode.Is(unicode.Prepended_Concatenation_Mark, r):
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\uFFFE', r == '\uFFFF':
			return -1
		}
		return r
	}, s)
}

func isJoiner(r rune) bool { return r == '\u200C' || r == '\u200D' }

// masked is a text as the files show it: clean, its secrets replaced.
type masked struct {
	shown  string
	secret bool // it held one
}

// maskText looks for secrets in the cleaned text: an invisible character
// inside one would hide it, and come out of the file with it. The joiners
// clean keeps are taken out when a secret shows without them.
func maskText(s string) masked {
	s = clean(s)
	if strings.ContainsFunc(s, isJoiner) {
		bare := strings.Map(func(r rune) rune {
			if isJoiner(r) {
				return -1
			}
			return r
		}, s)
		if red, kinds := redact.Text(bare); len(kinds) > 0 {
			return masked{red, true}
		}
	}
	red, kinds := redact.Text(s)
	return masked{red, len(kinds) > 0}
}

// quoted is s as a JSON string, which YAML reads as a double-quoted scalar:
// on one line, nothing in it can end it. The colon of "timestamp:" is
// escaped: okf validate looks for that word anywhere in the frontmatter and
// takes it for a leftover of the format's first version.
func quoted(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(strings.TrimSpace(clean(s))) // a string always encodes
	return strings.ReplaceAll(strings.TrimSuffix(b.String(), "\n"), "timestamp:", `timestamp\u003a`)
}

func isWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// inline is s on one line with every character that could start a Markdown
// construct escaped, so it renders as it was stored: no link, image,
// footnote, code span, HTML, entity or emphasis. The "(" after a "]" is
// escaped too: okf validate finds links with a pattern that ignores
// backslashes.
func inline(s string) string { return escape(oneLine(s)) }

func oneLine(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

func escape(line string) string {
	var b strings.Builder
	rs := []rune(line)
	at := func(i int) rune {
		if i < 0 || i >= len(rs) {
			return ' '
		}
		return rs[i]
	}
	for i, r := range rs {
		switch {
		case strings.ContainsRune("\\`*[]<~", r),
			r == '_' && (!isWord(at(i-1)) || !isWord(at(i+1))),
			r == '(' && at(i-1) == ']',
			r == '^' && at(i-1) == '[',
			r == '&' && (at(i+1) == '#' || isWord(at(i+1))):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

var orderedRE = regexp.MustCompile(`^(\d+)([.)])`)

// paragraphLine is one line of a text as a line of a paragraph: escaped,
// and never read as a heading, a quote, a list item, a rule, the underline
// of a heading or a table's.
func paragraphLine(line string) string {
	l := escape(strings.TrimSpace(line))
	if l != "" && strings.ContainsRune("#>-+=|:", rune(l[0])) {
		return `\` + l
	}
	return orderedRE.ReplaceAllString(l, `$1\$2`)
}

// block is a whole text as paragraphs: its line breaks are kept as hard
// ones, its blank lines separate paragraphs.
func block(s string) string {
	lines := strings.Split(strings.TrimSpace(clean(s)), "\n")
	var b strings.Builder
	for i, raw := range lines {
		l := paragraphLine(raw)
		b.WriteString(l)
		if l != "" && i+1 < len(lines) && strings.TrimSpace(lines[i+1]) != "" {
			b.WriteByte('\\')
		}
		b.WriteByte('\n')
	}
	return b.String()
}

var (
	headingRE = regexp.MustCompile(`^#{1,6}\s+(.*)$`)
	bulletRE  = regexp.MustCompile(`^( {0,6})[-*+]\s+(.*)$`)
)

// page is a page's text: its headings (one level down at least, under the
// export's own) and its bullets kept, everything else as block.
func page(s string) string {
	var b strings.Builder
	for _, raw := range strings.Split(strings.TrimSpace(clean(s)), "\n") {
		raw = strings.TrimRight(raw, " ")
		if m := headingRE.FindStringSubmatch(raw); m != nil {
			b.WriteString("## " + escape(strings.TrimSpace(m[1])) + "\n")
			continue
		}
		if m := bulletRE.FindStringSubmatch(raw); m != nil {
			b.WriteString(m[1] + "* " + paragraphLine(m[2]) + "\n")
			continue
		}
		b.WriteString(paragraphLine(raw) + "\n")
	}
	return b.String()
}

const maxTitle = 100

// clip is s on one line as a title, at most maxTitle characters.
func clip(s string) string {
	r := []rune(oneLine(s))
	if len(r) <= maxTitle {
		return string(r)
	}
	return strings.TrimSpace(string(r[:maxTitle-1])) + "…"
}

const maxName = 48

var (
	uuidRE   = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	hashedRE = regexp.MustCompile(`-[0-9a-f]{12}$`)
	// reservedRE: Windows device names, with any extension; the export's
	// and the format's own file names; a folder okf validate never enters.
	reservedRE = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9]|index|log|about|agents|node_modules)(\..*)?$|\.md$`)
)

// safeName is the folder or file name (without extension) of name: name
// itself when it is already a plain lower-case one, else its readable part
// and a hash of the whole name, so that two names never share a folder,
// whatever the file system makes of case, dots or length.
func safeName(name string) string { return safeNameOf(name, name) }

// safeNameOf is safeName of name, readable as shown: name with its secrets
// masked.
func safeNameOf(shown, name string) string {
	if uuidRE.MatchString(name) {
		return name
	}
	var b strings.Builder
	for _, r := range strings.ToLower(shown) {
		if b.Len() == maxName {
			break
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), ".-")
	if slug == name && !reservedRE.MatchString(slug) && !hashedRE.MatchString(slug) {
		return slug
	}
	if slug = strings.ReplaceAll(slug, ".", "-"); slug == "" {
		slug = "x"
	}
	sum := sha256.Sum256([]byte(name))
	return slug + "-" + hex.EncodeToString(sum[:6])
}
