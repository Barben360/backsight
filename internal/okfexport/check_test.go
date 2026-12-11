package okfexport

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// concept is a concept file as a reader of the format sees it. Its
// frontmatter is parsed by the strict grammar the export writes (JSON
// strings, lists of them, one-line mappings), a subset of YAML: a value
// that broke out of its quotes does not parse.
type concept struct {
	fields  map[string]string
	lists   map[string][]string
	maps    map[string]map[string]string
	sources []map[string]string
	body    string
	fm      string
}

var (
	fieldRE   = regexp.MustCompile(`^([a-z_]+): (.+)$`)
	pairRE    = regexp.MustCompile(`^([a-z_]+): ("(?:[^"\\]|\\.)*")(?:, |$)`)
	linkRE    = regexp.MustCompile(`\]\(\s*(?:<([^<>\r\n]*)>|([^)\s]+))(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)`) // okf validate's own
	dateRE    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	actorRE   = regexp.MustCompile(`^(?:[a-zA-Z][\w.-]*:\S+|[^\s/]+/[^\s/]+)$`)
	citations = regexp.MustCompile(`(?m)^#\s+Citations\s*$`)
)

func parseMapping(s string) (map[string]string, error) {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return nil, fmt.Errorf("not a mapping: %s", s)
	}
	in := s[1 : len(s)-1]
	out := map[string]string{}
	for in != "" {
		m := pairRE.FindStringSubmatch(in)
		if m == nil {
			return nil, fmt.Errorf("not a quoted pair: %s", in)
		}
		var v string
		if err := json.Unmarshal([]byte(m[2]), &v); err != nil {
			return nil, err
		}
		out[m[1]], in = v, in[len(m[0]):]
	}
	return out, nil
}

func parseConcept(text string) (concept, error) {
	c := concept{fields: map[string]string{}, lists: map[string][]string{}, maps: map[string]map[string]string{}}
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return c, fmt.Errorf("no frontmatter")
	}
	c.fm, c.body, ok = strings.Cut(rest, "\n---\n")
	if !ok {
		return c, fmt.Errorf("frontmatter not closed")
	}
	inSources := false
	for _, l := range strings.Split(c.fm, "\n") {
		if item, ok := strings.CutPrefix(l, "  - "); ok && inSources {
			m, err := parseMapping(item)
			if err != nil {
				return c, err
			}
			c.sources = append(c.sources, m)
			continue
		}
		if inSources = l == "sources:"; inSources {
			continue
		}
		m := fieldRE.FindStringSubmatch(l)
		if m == nil {
			return c, fmt.Errorf("not a field: %q", l)
		}
		var err error
		switch v := m[2]; v[0] {
		case '"':
			var s string
			err = json.Unmarshal([]byte(v), &s)
			c.fields[m[1]] = s
		case '[':
			var list []string
			err = json.Unmarshal([]byte(v), &list)
			c.lists[m[1]] = list
		default:
			c.maps[m[1]], err = parseMapping(v)
		}
		if err != nil {
			return c, fmt.Errorf("%q: %w", l, err)
		}
	}
	return c, nil
}

// readTree is every file under root, by slash path.
func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		rel, _ := filepath.Rel(root, p)
		files[filepath.ToSlash(rel)] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// checkFormat lists what `okf validate --strict --drift`
// (https://github.com/okf-memory/okf-agent-memory, v0.9.2) would report,
// warnings included, on the rules an export can break. It stands for the
// tool in CI, which runs no third-party binary.
func checkFormat(files map[string]string) []string {
	var bad []string
	report := func(f, format string, a ...any) { bad = append(bad, f+": "+fmt.Sprintf(format, a...)) }
	concepts := map[string]concept{}
	for f, text := range files {
		if path.Ext(f) != ".md" {
			report(f, "not a Markdown file")
			continue
		}
		for _, part := range strings.Split(f, "/") {
			if strings.HasPrefix(part, ".") || part == "node_modules" {
				report(f, "never read by the validator")
			}
		}
		switch {
		case f == "index.md":
			if !strings.HasPrefix(text, "---\nokf_version: \"0.2\"\n") {
				report(f, "declares no format version")
			}
		case path.Base(f) == "index.md":
			if strings.HasPrefix(text, "---") {
				report(f, "an index below the root has a frontmatter")
			}
		case f == "log.md":
			for _, l := range strings.Split(text, "\n") {
				if h, ok := strings.CutPrefix(l, "## "); ok && !dateRE.MatchString(strings.TrimSpace(h)) {
					report(f, "heading %q is not a date", h)
				}
			}
		default:
			c, err := parseConcept(text)
			if err != nil {
				report(f, "%v", err)
				continue
			}
			concepts[f] = c
			if strings.TrimSpace(c.fields["type"]) == "" {
				report(f, "no type")
			}
			if strings.Contains(c.fm, "timestamp:") {
				report(f, "legacy timestamp")
			}
			if citations.MatchString(c.body) {
				report(f, "legacy citations")
			}
			if g, ok := c.maps["generated"]; ok && (!actorRE.MatchString(g["by"]) || g["at"] == "") {
				report(f, "generated without its author or time")
			}
			for i, s := range c.sources {
				if s["resource"] == "" {
					report(f, "sources[%d] has no resource", i)
				}
				if d := s["last_modified"]; d != "" && !dateRE.MatchString(d) {
					report(f, "sources[%d].last_modified %q is not a day", i, d)
				}
			}
		}
	}
	isDir := func(p string) bool {
		for f := range files {
			if strings.HasPrefix(f, p+"/") {
				return true
			}
		}
		return false
	}
	linked, listed := map[string]bool{}, map[string]bool{}
	for f, text := range files {
		c, isConcept := concepts[f]
		if isConcept {
			text = c.body // the validator reads no link in a frontmatter
		}
		for _, m := range linkRE.FindAllStringSubmatch(text, -1) {
			href := m[1] + m[2]
			if strings.HasPrefix(href, "https://") {
				linked[f] = true
				continue
			}
			to := path.Join(path.Dir(f), href)
			_, toConcept := concepts[to]
			switch {
			case toConcept:
				if isConcept {
					linked[f], linked[to] = true, true
				} else if path.Dir(f) == path.Dir(to) {
					listed[to] = true
				}
			case strings.HasSuffix(href, "/") && isDir(to):
			case !isConcept && files[to] != "":
			default:
				report(f, "broken link to %s", href)
			}
		}
	}
	for f := range concepts {
		if !linked[f] && len(concepts) > 1 {
			report(f, "orphan")
		}
		if !listed[f] {
			report(f, "not listed in its folder's index")
		}
	}
	slices.Sort(bad)
	return bad
}

// The check itself must bite: each rule broken by hand is reported.
func TestCheckFormatReportsEachBrokenRule(t *testing.T) {
	const about = "projects/a/about.md"
	const obs = "projects/a/observations/" + idA1 + ".md"
	for _, c := range []struct {
		file, old, new, want string
	}{
		{"index.md", `okf_version: "0.2"`, `x: "1"`, "no format version"},
		{"projects/a/index.md", "# a", "---\n# a", "below the root has a frontmatter"},
		{"log.md", "## 2026", "## on 2026", "is not a date"},
		{obs, `type: "Observation"`, `type: " "`, "no type"},
		{obs, "---\n", "", "no frontmatter"},
		{obs, `title: "`, `title: "a" b "`, "invalid"},
		{obs, "# Sources", "# Citations", "legacy citations"},
		{obs, `title: "`, `title: "timestamp: `, "legacy timestamp"},
		{obs, `by: "process:hindsight"`, `by: "someone"`, "generated without"},
		{obs, `resource: "hindsight:`, `resourc: "hindsight:`, "has no resource"},
		{obs, `last_modified: "2026`, `last_modified: "on 2026`, "is not a day"},
		{obs, "# Sources", "[x](gone.md)", "broken link to gone.md"},
		{obs, "(../about.md)", "", "orphan"},
		{"projects/a/observations/index.md", "(" + idA1 + ".md)", "", "not listed"},
		{about, "", "", ""},
	} {
		files := readTree(t, export(t, testBank(), Options{}))
		if bad := checkFormat(files); len(bad) != 0 {
			t.Fatalf("before any change: %q", bad)
		}
		if c.want == "" {
			continue
		}
		if !strings.Contains(files[c.file], c.old) {
			t.Fatalf("%s holds no %q:\n%s", c.file, c.old, files[c.file])
		}
		files[c.file] = strings.Replace(files[c.file], c.old, c.new, 1)
		if bad := strings.Join(checkFormat(files), "\n"); !strings.Contains(bad, c.want) {
			t.Errorf("%s, %q → %q: want %q, got %q", c.file, c.old, c.new, c.want, bad)
		}
	}
}
