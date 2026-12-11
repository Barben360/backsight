package okfexport

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

const (
	idA1 = "a1111111-0000-4000-8000-000000000001"
	idF1 = "f1111111-0000-4000-8000-000000000001"
	idF2 = "f2222222-0000-4000-8000-000000000002"
)

var exportedAt = time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)

func at(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

func memory(id, text string, tags ...string) hindsight.Memory {
	return hindsight.Memory{ID: id, Text: text, Tags: tags, MentionedAt: at("2026-11-30T10:20:30Z"), UpdatedAt: at("2026-12-01T00:00:00Z")}
}

// testBank is a small bank: project a with an observation drawn from two
// facts and a page, and a fact nothing sums up yet.
func testBank() *Bank {
	o := memory(idA1, "a uses PostgreSQL 16", "project:a", "source:chat")
	o.OccurredStart, o.OccurredEnd = "2026-11-28T00:00:00+00:00", "2026-11-29T00:00:00+00:00"
	o.SourceMemoryIDs = []string{idF2, idF1}
	f1 := memory(idF1, "PostgreSQL 16 was chosen for a", "project:a", "source:chat", "kind:decision")
	f1.DocumentID, f1.MentionedAt, f1.OccurredStart = "conversation:s1@a#1", at("2026-11-20T09:08:07Z"), "2026-11-19T00:00:00+00:00"
	f2 := memory(idF2, "partial indexes are required", "project:a", "source:note")
	f2.DocumentID, f2.MentionedAt = "note:n2", at("2026-11-21T01:02:03Z")
	loose := memory("f3333333-0000-4000-8000-000000000003", "a loose fact", "project:a")
	return &Bank{
		Observations: []hindsight.Memory{o},
		Facts:        map[string]hindsight.Memory{f1.ID: f1, f2.ID: f2, loose.ID: loose},
		Pages: []hindsight.MentalModel{{ID: "backsight-brief-a-12ab", Name: "backsight briefing: a", Tags: []string{"project:a"},
			Content: "## In force\n- keep `x` in [brackets](gone.md)\n- # no heading\n\nplain", LastRefreshedAt: "2026-12-02T00:00:00+00:00"}},
	}
}

func idOf(i int) string { return fmt.Sprintf("c%07x-0000-4000-8000-000000000000", i) }

func newExport(t *testing.T, b *Bank, opt Options) *Export {
	t.Helper()
	x, err := New(context.Background(), b, opt, nil)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// export writes b to a new folder and returns it.
func export(t *testing.T, b *Bank, opt Options) string {
	t.Helper()
	x := newExport(t, b, opt)
	target := filepath.Join(t.TempDir(), "out")
	if err := x.Write(context.Background(), target, exportedAt, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	return target
}

func parsed(t *testing.T, files map[string]string, name string) concept {
	t.Helper()
	text, ok := files[name]
	if !ok {
		t.Fatalf("no %s in the export", name)
	}
	c, err := parseConcept(text)
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, text)
	}
	return c
}

func TestAnObservationKeepsItsSourcesAndDates(t *testing.T) {
	files := readTree(t, export(t, testBank(), Options{}))
	c := parsed(t, files, "projects/a/observations/"+idA1+".md")
	for k, want := range map[string]string{
		"title": "a uses PostgreSQL 16", "date": "2026-11-28T00:00:00Z", "mentioned_at": "2026-11-30T10:20:30Z",
		"occurred_start": "2026-11-28T00:00:00Z", "occurred_end": "2026-11-29T00:00:00Z",
	} {
		if c.fields[k] != want {
			t.Errorf("%s = %q, want %q", k, c.fields[k], want)
		}
	}
	if got := c.maps["generated"]["at"]; got != "2026-12-01T00:00:00Z" {
		t.Errorf("generated.at = %q", got)
	}
	if !slices.Equal(c.lists["kinds"], []string{"decision"}) || !slices.Equal(c.lists["tags"], []string{"project:a", "source:chat"}) {
		t.Errorf("kinds %q, tags %q", c.lists["kinds"], c.lists["tags"])
	}
	want := []map[string]string{
		{"id": idF1, "resource": "hindsight:document/conversation:s1@a%231", "title": "PostgreSQL 16 was chosen for a",
			"last_modified": "2026-11-20", "mentioned_at": "2026-11-20T09:08:07Z", "occurred_start": "2026-11-19T00:00:00Z"},
		{"id": idF2, "resource": "hindsight:document/note:n2", "title": "partial indexes are required",
			"last_modified": "2026-11-21", "mentioned_at": "2026-11-21T01:02:03Z"},
	}
	if fmt.Sprint(c.sources) != fmt.Sprint(want) {
		t.Errorf("sources\n%v\nwant\n%v", c.sources, want)
	}
	for _, line := range []string{"a uses PostgreSQL 16\n", "* 2026-11-20, decision: PostgreSQL 16 was chosen for a (document conversation:s1@a#1)\n",
		"* 2026-11-21: partial indexes are required (document note:n2)\n"} {
		if !strings.Contains(c.body, line) {
			t.Errorf("the body lacks %q:\n%s", line, c.body)
		}
	}
	if list := files["projects/a/observations/index.md"]; !strings.Contains(list, "# 2026-11\n\n* [a uses PostgreSQL 16]("+idA1+".md) - 2026-11-28, decision\n") {
		t.Errorf("index:\n%s", list)
	}
}

// A source the server no longer lists, an observation without any, and the
// facts nothing sums up are said, in the files and in the report.
func TestWhatIsMissingIsSaid(t *testing.T) {
	b := testBank()
	delete(b.Facts, idF1)
	b.Observations = append(b.Observations, memory("a2222222-0000-4000-8000-000000000002", "no source", "project:a"))
	x := newExport(t, b, Options{})
	if x.SourcesGone != 1 || x.WithoutSources != 1 || x.FactsLeftOut != 1 || x.Groups[0].FactsLeftOut != 1 {
		t.Errorf("report: %+v", x.Report)
	}
	files := readTree(t, export(t, b, Options{}))
	if bad := checkFormat(files); len(bad) > 0 {
		t.Errorf("format: %q", bad)
	}
	c := parsed(t, files, "projects/a/observations/"+idA1+".md")
	if len(c.sources) != 2 || c.sources[0]["id"] != idF1 || c.sources[0]["title"] != "no longer on the server" || !strings.Contains(c.body, "no longer on the server ("+idF1+")") {
		t.Errorf("the retired source is not named: %v\n%s", c.sources, c.body)
	}
	if c := parsed(t, files, "projects/a/observations/a2222222-0000-4000-8000-000000000002.md"); !strings.Contains(c.body, "The server names none.") {
		t.Errorf("no word of the missing sources:\n%s", c.body)
	}
	for _, f := range []string{"index.md", "projects/a/about.md"} {
		if !strings.Contains(files[f], "1 fact left out: no observation of this export is drawn from them") {
			t.Errorf("%s does not say what is left out:\n%s", f, files[f])
		}
	}
}

// hostileNames are project names that would leave the folder, meet another
// one's folder, hide it or break it on some system.
var hostileNames = []string{"..", ".", "../../escape", "/etc/passwd", `..\..\win`, `C:\x`, "a/b", "a-b", "A-B", "a b", "Alpha", "alpha", "ALPHA", ".claude", "claude",
	"con", "CON", "nul.txt", "com1", "index", "index.md", "node_modules", "trailing.", "trailing ", "trailing", strings.Repeat("x", 300), strings.Repeat("x", 301),
	"été", "ete", "a\nb", "a\x00b", "---", "# x", "](x.md)", `"quoted": {`, "several-projects", "no-project", "projects", "claude-" + strings.Repeat("0", 12)}

var plainNameRE = regexp.MustCompile(`^[a-z0-9_][a-z0-9._-]{0,60}$`)

// Each memory names its project in its text, so a file holding another
// project's is a leak, whatever the names.
func TestEachProjectsMemoriesStayInItsFolder(t *testing.T) {
	b := &Bank{Facts: map[string]hindsight.Memory{}}
	marker := func(i int) string { return fmt.Sprintf("marker%03d", i) }
	add := func(i int, tags ...string) {
		id := func(kind int) string { return fmt.Sprintf("%08x-%04x-4000-8000-000000000000", i, kind) }
		o, f := memory(id(1), marker(i)+" observation", tags...), memory(id(2), marker(i)+" fact", tags...)
		f.DocumentID = "conversation:" + marker(i)
		o.SourceMemoryIDs = []string{f.ID}
		b.Observations, b.Facts[f.ID] = append(b.Observations, o), f
		b.Pages = append(b.Pages, hindsight.MentalModel{ID: "page " + marker(i), Name: marker(i), Content: marker(i) + " page", Tags: tags})
	}
	for i, n := range hostileNames {
		add(i, "project:"+n)
	}
	several, none := len(hostileNames), len(hostileNames)+1
	add(several, "project:alpha", "project:beta")
	add(none, "source:chat")
	// alpha's observation also drawn from a fact of claude, and from one of
	// both alpha and beta
	alpha := slices.Index(hostileNames, "alpha")
	claude := slices.Index(hostileNames, "claude")
	b.Observations[alpha].SourceMemoryIDs = append(b.Observations[alpha].SourceMemoryIDs, b.Observations[claude].SourceMemoryIDs[0], b.Observations[several].SourceMemoryIDs[0])

	target := export(t, b, Options{})
	if entries, err := os.ReadDir(filepath.Dir(target)); err != nil || len(entries) != 1 {
		t.Fatalf("written beside the export: %v %v", entries, err)
	}
	files := readTree(t, target)
	if bad := checkFormat(files); len(bad) > 0 {
		t.Errorf("format: %q", bad)
	}
	markerRE := regexp.MustCompile(`marker\d{3}`)
	dirOf := map[string]string{} // marker → its folder
	folders := map[string]bool{}
	for f, text := range files {
		parts := strings.Split(f, "/")
		for _, p := range parts {
			if !plainNameRE.MatchString(strings.TrimSuffix(p, ".md")) {
				t.Errorf("%q: not a plain name", f)
			}
		}
		dir := parts[0]
		if dir == projectsDir {
			dir += "/" + parts[1]
			folders[dir] = true
		}
		for _, m := range markerRE.FindAllString(text, -1) {
			if have := dirOf[m]; have != "" && have != dir {
				t.Errorf("%s is in both %s and %s", m, have, dir)
			}
			dirOf[m] = dir
		}
	}
	if len(folders) != len(hostileNames) {
		t.Errorf("%d project folders for %d projects", len(folders), len(hostileNames))
	}
	if dirOf[marker(several)] != severalDir || dirOf[marker(none)] != noneDir {
		t.Errorf("several in %q, none in %q", dirOf[marker(several)], dirOf[marker(none)])
	}
	seen := map[string]string{}
	for i, n := range hostileNames {
		dir := dirOf[marker(i)]
		if !strings.HasPrefix(dir, projectsDir+"/") || seen[dir] != "" {
			t.Errorf("project %q is in %q, with %q", n, dir, seen[dir])
		}
		seen[dir] = n
	}
	// the other projects' sources are still named, by id and date
	c := parsed(t, files, "projects/alpha/observations/"+b.Observations[alpha].ID+".md")
	if len(c.sources) != 3 {
		t.Fatalf("alpha's sources: %v", c.sources)
	}
	withheld := 0
	for _, s := range c.sources {
		if s["title"] == "from another project, text left out" && s["last_modified"] == "2026-11-30" && strings.HasPrefix(s["resource"], "hindsight:memory/") {
			withheld++
		}
	}
	if withheld != 2 {
		t.Errorf("alpha's sources: %v", c.sources)
	}
}

// hostileTexts try to close a frontmatter, a quote or a code span, to add
// headings, links, footnotes or HTML, or to look like the format's own
// leftovers.
var hostileTexts = []string{
	"---\ntype: Forged\n---\n# Forged", "x\n---\ny", "x\n===\ny", "# Forged heading", "  ## Forged", "> quote", "- item\n* item\n+ item\n1. item\n2) item",
	"[link](https://evil.example) ![img](x.png) [gone](missing.md) [ref]: x", "]( missing.md )", "[^note] and [^1]: note", "<script>alert(1)</script> <!-- <https://evil.example>",
	"```\nfence never closed", "~~~\nfence", "`code](missing.md)`", `\[already\](missing.md) \`, "a | b\n--|--\n1 | 2", "&lt;b&gt; &#91;x&#93;(y.md)", "**bold** __init__ *a*",
	"# Citations", "timestamp: 2026-01-01", "a\r\n# Forged\rb\u2028# Forged\u0085# Forged", "bidi \u202Egnp.exe", "nul \x00 bell \x07 \x1b[31m", "\xff\xfe broken utf-8", "\"quoted\": {a: b}, # comment", "",
	"line one\nline two\n\nparagraph two",
}

// hostileTextBank holds each of them as a project's name, an observation, a
// fact, a kind, a document's id and a page.
func hostileTextBank() *Bank {
	b := &Bank{Facts: map[string]hindsight.Memory{}}
	for i, s := range hostileTexts {
		id := func(kind int) string { return fmt.Sprintf("%08x-%04x-4000-8000-000000000000", i, kind) }
		tag := "project:" + s
		o, f := memory(id(1), s, tag, s), memory(id(2), s, tag, "kind:"+s)
		f.DocumentID = s
		o.SourceMemoryIDs = []string{f.ID}
		b.Observations, b.Facts[f.ID] = append(b.Observations, o), f
		b.Pages = append(b.Pages, hindsight.MentalModel{ID: s + "/../..", Name: s, Content: s + "\n\n- " + s, Tags: []string{tag}})
	}
	return b
}

// Nothing a memory holds is read as structure: the only headings, links
// and lists are the export's.
func TestHostileTextStaysText(t *testing.T) {
	files := readTree(t, export(t, hostileTextBank(), Options{}))
	if bad := checkFormat(files); len(bad) > 0 {
		t.Errorf("format:\n%s", strings.Join(bad, "\n"))
	}
	unescaped := regexp.MustCompile("(?:^|[^\\\\])(?:\\\\\\\\)*([`<]|\\[(?:\\\\.|[^\\]\\\\])*\\]\\(([^)]*)\\)|\\[|!\\[|\\*\\*|~~)")
	structure := regexp.MustCompile(`^\s*(#|>|[-+*] |\d+[.)] |---|===|\||~~~)`)
	ownLink := regexp.MustCompile(`^(\.\./about\.md|https://github\.com/Barben360/backsight|observations/|pages/)$`)
	n := 0
	for f, text := range files {
		if strings.HasSuffix(f, "index.md") || f == "log.md" {
			continue
		}
		c, err := parseConcept(text)
		if err != nil {
			t.Errorf("%s: %v\n%s", f, err, text)
			continue
		}
		for _, r := range text {
			if r != '\n' && (r < ' ' || r >= 0x7f && r <= 0x9f || r >= 0x202a && r <= 0x202e) {
				t.Errorf("%s holds the control character %U", f, r)
			}
		}
		if c.fields["type"] == "Forged" {
			t.Errorf("%s: forged frontmatter", f)
		}
		isObs, sources := strings.Contains(f, "/observations/"), false
		for _, l := range strings.Split(c.body, "\n") {
			for _, m := range unescaped.FindAllStringSubmatch(l, -1) {
				if !ownLink.MatchString(m[2]) {
					t.Errorf("%s: live markup %q in %q", f, m[0], l)
				}
			}
			if !isObs {
				continue
			}
			n++
			if l == "# Sources" {
				sources = true
				continue
			}
			if own := sources && strings.HasPrefix(l, "* 2026-11-30"); structure.MatchString(l) && !own {
				t.Errorf("%s: %q is read as structure", f, l)
			}
		}
	}
	if n < 5*len(hostileTexts) {
		t.Fatalf("%d lines checked", n)
	}
}

// The escapes render as the text stored: taking them off gives it back.
func TestEscapesKeepTheText(t *testing.T) {
	for _, s := range []string{"`memory_search` in internal/cli/mcp.go [recall] (a & b) **/x_* ~/.claude", `C:\x\[y]`, "__init__ 1. x", "# not a heading", "3) x", "AT&T &amp; <b>"} {
		unescape := regexp.MustCompile(`\\([[:punct:]])`)
		if got := unescape.ReplaceAllString(strings.TrimSuffix(block(s), "\n"), "$1"); got != s {
			t.Errorf("block(%q) reads %q", s, got)
		}
		if got := unescape.ReplaceAllString(inline(s), "$1"); got != s {
			t.Errorf("inline(%q) reads %q", s, got)
		}
	}
	if got := inline("memory_search(x) and a_b"); got != "memory_search(x) and a_b" {
		t.Errorf("a plain identifier is escaped: %q", got)
	}
	if got, want := block("one\ntwo\n\nthree"), "one\\\ntwo\n\nthree\n"; got != want {
		t.Errorf("line breaks: %q, want %q", got, want)
	}
}

func TestAPageKeepsItsHeadingsAndBullets(t *testing.T) {
	c := parsed(t, readTree(t, export(t, testBank(), Options{})), "projects/a/pages/backsight-brief-a-12ab.md")
	if want := "# backsight briefing: a\n\n## In force\n* keep \\`x\\` in \\[brackets\\]\\(gone.md)\n* \\# no heading\n\nplain\n"; !strings.Contains(c.body, want) {
		t.Errorf("page:\n%s\nwant\n%s", c.body, want)
	}
	if c.fields["type"] != "Page" || c.maps["generated"]["at"] != "2026-12-02T00:00:00Z" {
		t.Errorf("frontmatter %v %v", c.fields, c.maps)
	}
}

// The same memory gives the same bytes, whatever the order the server
// lists it in; the date and version of the export are in log.md alone.
func TestTheSameMemoryGivesTheSameFiles(t *testing.T) {
	src := sourceOf(6) // all of one date
	for i := range src.memories["observation"] {
		src.memories["observation"][i].SourceMemoryIDs = []string{"world-1", "experience-2", "world-0"}
		src.memories["observation"][i].Tags = []string{"project:a", "source:chat"}
	}
	write := func(at time.Time, version string) map[string]string {
		b, err := Read(context.Background(), src, nil)
		if err != nil {
			t.Fatal(err)
		}
		x := newExport(t, b, Options{})
		target := filepath.Join(t.TempDir(), "out")
		if err := x.Write(context.Background(), target, at, version); err != nil {
			t.Fatal(err)
		}
		return readTree(t, target)
	}
	first := write(exportedAt, "1.2.3")
	for _, l := range src.memories {
		slices.Reverse(l)
		for i := range l {
			slices.Reverse(l[i].Tags)
			slices.Reverse(l[i].SourceMemoryIDs)
		}
	}
	slices.Reverse(src.pages)
	second := write(exportedAt.AddDate(0, 1, 0), "9.9.9")
	if !strings.Contains(first["log.md"], "## 2026-12-11") || !strings.Contains(first["log.md"], "1.2.3") || !strings.Contains(second["log.md"], "## 2027-01-11") {
		t.Errorf("log.md:\n%s\n%s", first["log.md"], second["log.md"])
	}
	delete(first, "log.md")
	delete(second, "log.md")
	if len(first) != len(second) {
		t.Fatalf("%d files, then %d", len(first), len(second))
	}
	for f, text := range first {
		if second[f] != text {
			t.Errorf("%s changed:\n%s\n---\n%s", f, text, second[f])
		}
	}
}

func TestOnlyTheProjectsAskedFor(t *testing.T) {
	b := testBank()
	b.Observations = append(b.Observations, memory("b1111111-0000-4000-8000-000000000001", "of b", "project:b"), memory("c1111111-0000-4000-8000-000000000001", "of none"))
	files := readTree(t, export(t, b, Options{Projects: []string{"b"}}))
	for f := range files {
		if f != "index.md" && f != "log.md" && !strings.HasPrefix(f, "projects/b/") {
			t.Errorf("%s is not of project b", f)
		}
	}
	if files["projects/b/observations/b1111111-0000-4000-8000-000000000001.md"] == "" || !strings.Contains(files["index.md"], "limited to the projects below") {
		t.Errorf("index.md:\n%s", files["index.md"])
	}
	var unknown UnknownProjectError
	if _, err := New(context.Background(), b, Options{Projects: []string{"b", "nope"}}, nil); !errors.As(err, &unknown) || unknown.Name != "nope" {
		t.Errorf("an unknown project: %v", err)
	}
	if _, err := New(context.Background(), b, Options{Projects: []string{""}}, nil); !errors.As(err, &unknown) {
		t.Errorf("an empty name: %v", err)
	}
}

func TestTheSharedPoolIsNamed(t *testing.T) {
	b := testBank()
	files := readTree(t, export(t, b, Options{Transverse: []string{"a"}}))
	if !strings.Contains(files["projects/a/about.md"], "The memory every project shares.") {
		t.Errorf("about.md:\n%s", files["projects/a/about.md"])
	}
}

func TestAnEmptyMemory(t *testing.T) {
	files := readTree(t, export(t, &Bank{}, Options{}))
	if len(files) != 2 || !strings.Contains(files["index.md"], "0 observations, 0 pages.") {
		t.Errorf("%v", files)
	}
}

func TestTheFilesAreTheUsersAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes are Unix's; the folder's access list is fsutil's")
	}
	target := export(t, testBank(), Options{})
	err := filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if want := map[bool]fs.FileMode{true: 0o700, false: 0o600}[d.IsDir()]; err == nil && st.Mode().Perm() != want {
			t.Errorf("%s is %v, want %v", p, st.Mode().Perm(), want)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAFolderInUseIsRefusedAndLeftAlone(t *testing.T) {
	dir := t.TempDir()
	write := func(p string) {
		if err := os.WriteFile(filepath.Join(dir, p), []byte("mine"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"full", "empty", "cwd"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("full/.hidden")
	write("file")
	t.Chdir(filepath.Join(dir, "cwd"))
	x := newExport(t, testBank(), Options{})
	refused := []string{"full", "file", "cwd", "missing/out", "file/out"}
	if os.Symlink(filepath.Join(dir, "empty"), filepath.Join(dir, "link")) == nil {
		refused = append(refused, "link")
	}
	for _, p := range refused {
		if err := x.Write(context.Background(), filepath.Join(dir, p), exportedAt, "1"); !errors.Is(err, ErrTarget) {
			t.Errorf("%s: %v", p, err)
		}
	}
	for _, p := range []string{"full/.hidden", "file"} {
		if raw, err := os.ReadFile(filepath.Join(dir, p)); err != nil || string(raw) != "mine" {
			t.Errorf("%s: %q %v", p, raw, err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, "empty")); len(entries) != 0 {
		t.Errorf("written through the link: %v", entries)
	}
	if err := x.Write(context.Background(), filepath.Join(dir, "empty"), exportedAt, "1"); err != nil {
		t.Errorf("an empty folder: %v", err)
	}
}

// watched is a context that calls step each time it is asked whether it
// ended, before it answers.
type watched struct {
	context.Context
	step func() error
}

func (w watched) Err() error { return w.step() }

// While the export is written, and after it stopped midway, no folder has
// the name asked for; what a kill would leave is named as partial.
func TestAnExportCutShortNeverHasTheNameAskedFor(t *testing.T) {
	x := newExport(t, testBank(), Options{})
	// whole, counting the steps
	steps := 0
	if err := x.Write(watched{context.Background(), func() error { steps++; return nil }}, filepath.Join(t.TempDir(), "out"), exportedAt, "1"); err != nil || steps < 8 {
		t.Fatalf("%d steps, %v", steps, err)
	}
	for stop := 1; stop <= steps; stop++ {
		parent := t.TempDir()
		n := 0
		err := x.Write(watched{context.Background(), func() error {
			n++
			entries, _ := os.ReadDir(parent)
			if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "out.partial-") {
				t.Errorf("step %d of %d: %v", n, steps, entries)
			}
			if n >= stop {
				return context.Canceled
			}
			return nil
		}}, filepath.Join(parent, "out"), exportedAt, "1")
		if !errors.Is(err, context.Canceled) {
			t.Errorf("stopped at step %d: %v", stop, err)
		}
		if entries, _ := os.ReadDir(parent); len(entries) != 0 {
			t.Errorf("stopped at step %d: left %v", stop, entries)
		}
	}
}

// A file that cannot be written fails the whole export.
func TestAFailedWriteLeavesNoExport(t *testing.T) {
	b := testBank()
	b.Observations = append(b.Observations, b.Observations[0]) // the same file twice
	x := newExport(t, b, Options{})
	parent := t.TempDir()
	if err := x.Write(context.Background(), filepath.Join(parent, "out"), exportedAt, "1"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v", err)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
}

// A long text is cut in titles only: its file holds all of it, and its
// sources'.
func TestALongTextIsWholeInItsFile(t *testing.T) {
	b := testBank()
	long := strings.TrimSpace(strings.Repeat("word ", 400)) + " end"
	b.Observations[0].Text = long
	f := b.Facts[idF1]
	f.Text = long + " of the fact"
	b.Facts[idF1] = f
	c := parsed(t, readTree(t, export(t, b, Options{})), "projects/a/observations/"+idA1+".md")
	if !strings.Contains(c.body, long+"\n") || !strings.Contains(c.body, long+" of the fact") {
		t.Errorf("cut:\n%s", c.body)
	}
	if n := len([]rune(c.fields["title"])); n > maxTitle || !strings.HasSuffix(c.fields["title"], "…") {
		t.Errorf("title of %d characters: %q", n, c.fields["title"])
	}
}
