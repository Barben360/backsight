package okfexport

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/recall"
)

// okfVersion is the version of the format the export declares: the one its
// authors publish (https://github.com/GoogleCloudPlatform/knowledge-catalog).
const okfVersion = "0.2"

const homepage = "https://github.com/Barben360/backsight"

// ErrTarget: the folder asked for cannot take an export.
var ErrTarget = errors.New("the export needs a new or empty folder")

// partialSuffix and the digits os.MkdirTemp puts at its end are added to
// the folder's name, of at most 255 bytes.
const (
	partialSuffix = ".partial-"
	maxTargetName = 255 - len(partialSuffix) - 10
)

// mountPoint is fsutil.MountPoint; tests replace it.
var mountPoint = fsutil.MountPoint

// CheckTarget refuses a target that is anything but missing, in a folder
// that exists, or an empty folder the export can take the place of: not the
// current one (a shell in it would be left nowhere), nor a mount point.
func CheckTarget(target string) error {
	parent := filepath.Dir(target)
	if parent == target {
		return fmt.Errorf("%w: %s is a root", ErrTarget, target)
	}
	if n := len(filepath.Base(target)); n > maxTargetName {
		return fmt.Errorf("%w: its name is too long (%d bytes, at most %d)", ErrTarget, n, maxTargetName)
	}
	if p, err := os.Stat(parent); err != nil || !p.IsDir() {
		return fmt.Errorf("%w: %s is not a folder", ErrTarget, parent)
	}
	st, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%w: %s is not a folder", ErrTarget, target)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%w: %s is not empty", ErrTarget, target)
	}
	if cwd, err := os.Stat("."); err == nil && os.SameFile(cwd, st) {
		return fmt.Errorf("%w: %s is the current folder", ErrTarget, target)
	}
	if mountPoint(target) {
		return fmt.Errorf("%w: a disk is mounted on %s, name a folder in it", ErrTarget, target)
	}
	return nil
}

// Write writes the export to target, whole or not at all: into a sibling
// named <target>.partial-<random> first, renamed at the end, removed when
// anything fails or ctx ends. at and version go to log.md alone, so two
// exports of the same memory differ there only.
func (x *Export) Write(ctx context.Context, target string, at time.Time, version string) (err error) {
	if err := CheckTarget(target); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(target), filepath.Base(target)+partialSuffix+"*") // 0700
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			if rerr := fsutil.RemoveAllRetry(tmp); rerr != nil {
				err = fmt.Errorf("%w (an incomplete export is left in %s)", err, tmp)
			}
		}
	}()
	if err := fsutil.MakePrivate(tmp); err != nil {
		return err
	}
	w := &writer{ctx: ctx, root: tmp}
	w.mkdir(projectsDir)
	for _, g := range x.Groups {
		if w.stopped() {
			break
		}
		x.writeGroup(w, g)
	}
	w.file("log.md", fmt.Sprintf("# Log\n\n## %s\n\n* **Export**: %s, by backsight %s.\n", at.UTC().Format(time.DateOnly), counts(x.Observations, x.Pages), inline(version)))
	w.file("index.md", x.rootIndex())
	if w.err != nil {
		return w.err
	}
	// What appeared there meanwhile is the user's: said plainly when seen
	// here, and never replaced by MoveDir.
	if err := CheckTarget(target); err != nil {
		return fmt.Errorf("%w now: no export was written", err)
	}
	if err := fsutil.MoveDir(tmp, target); err != nil {
		return err
	}
	x.Files, x.Bytes = w.files, w.bytes
	return nil
}

// writer creates the export's folders and files, never opening one that
// exists; after a first error, or once ctx ended, it does nothing.
type writer struct {
	ctx   context.Context
	root  string
	files int
	bytes int64
	err   error
}

// stopped tells that nothing more is written: nothing more is worth
// formatting.
func (w *writer) stopped() bool {
	if w.err == nil {
		w.err = w.ctx.Err()
	}
	return w.err != nil
}

func (w *writer) path(rel string) (string, bool) {
	if !w.stopped() && !filepath.IsLocal(filepath.FromSlash(rel)) {
		w.err = fmt.Errorf("%s would leave the export", rel)
	}
	return filepath.Join(w.root, filepath.FromSlash(rel)), w.err == nil
}

func (w *writer) mkdir(rel string) {
	if p, ok := w.path(rel); ok {
		w.err = os.Mkdir(p, 0o700)
	}
}

func (w *writer) file(rel, text string) {
	p, ok := w.path(rel)
	if !ok {
		return
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		w.err = err
		return
	}
	_, werr := f.WriteString(text)
	w.err = errors.Join(werr, f.Close())
	w.files++
	w.bytes += int64(len(text))
}

func counts(observations, pages int) string {
	return plural(observations, "observation") + ", " + plural(pages, "page")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// leftOut are the lines that say what is in no file.
func leftOut(facts, blank int) string {
	s := ""
	if facts > 0 {
		s += "* " + plural(facts, "fact") + " left out: no observation of this export is drawn from them\n"
	}
	if blank > 0 {
		s += "* " + plural(blank, "page") + " the server has not written yet, left out\n"
	}
	return s
}

func (x *Export) rootIndex() string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nokf_version: %q\ntitle: \"backsight memory\"\n---\n\n# backsight memory\n\n%s.\n", okfVersion, counts(x.Observations, x.Pages))
	if x.limited {
		b.WriteString("\nThis export was limited to the projects below: other projects, memories of several projects and memories with no project are not in it.\n")
	} else if len(x.Groups) == 0 {
		b.WriteString("\nThe memory was empty.\n")
	}
	section := ""
	for _, g := range x.Groups {
		s := "# Projects"
		if g.Project == "" {
			s = "# Other memories"
		}
		if s != section {
			b.WriteString("\n" + s + "\n\n")
			section = s
		}
		fmt.Fprintf(&b, "* [%s](%s/index.md) - %s\n", inline(clip(g.title)), g.Dir, counts(g.Observations, g.Pages))
	}
	if s := leftOut(x.FactsLeftOut, x.PagesBlank); s != "" {
		b.WriteString("\n# Left out\n\n" + s)
	}
	return b.String()
}

func (x *Export) writeGroup(w *writer, g *Group) {
	title := inline(clip(g.title))
	w.mkdir(g.Dir)

	var about strings.Builder
	var f front
	if g.Project != "" {
		f.add("type", "Project")
		f.list("tags", []string{"project:" + g.Project})
	} else {
		f.add("type", "Collection")
	}
	f.add("title", clip(g.title))
	fmt.Fprintf(&about, "%s# %s\n\n%s\n\n", f.String(), title, g.note)
	index := fmt.Sprintf("# %s\n\n* [About](about.md) - %s\n", title, counts(g.Observations, g.Pages))
	if g.Observations > 0 {
		fmt.Fprintf(&about, "* %s: [observations](observations/)\n", plural(g.Observations, "observation"))
		index += "* [Observations](observations/index.md) - by month, newest first\n"
	}
	if g.Pages > 0 {
		fmt.Fprintf(&about, "* %s: [pages](pages/)\n", plural(g.Pages, "page"))
		index += "* [Pages](pages/index.md) - what the server wrote from these memories\n"
	}
	about.WriteString(leftOut(g.FactsLeftOut, g.PagesBlank))
	// The link also keeps a project with nothing but facts from being an
	// orphan, which okf validate --strict refuses.
	about.WriteString("\nExported by [backsight](" + homepage + ").\n")
	w.file(g.Dir+"/about.md", about.String())
	w.file(g.Dir+"/index.md", index)

	if g.Observations > 0 {
		x.writeObservations(w, g, title)
	}
	if g.Pages > 0 {
		w.mkdir(g.Dir + "/pages")
		list := "# Pages of " + title + "\n\n"
		for _, p := range g.pages {
			if w.stopped() {
				return
			}
			name := x.show(p.Name)
			if name == "" {
				name = x.show(p.ID)
			}
			file := safeNameOf(x.show(p.ID), p.ID) + ".md"
			refreshed := hindsight.ServerTime(p.LastRefreshedAt)
			var f front
			f.add("type", "Page")
			f.add("title", clip(name))
			f.list("tags", x.showAll(p.Tags))
			f.generated(refreshed)
			w.file(g.Dir+"/pages/"+file, f.String()+"# "+inline(clip(name))+"\n\n"+page(p.Content)+aboutLink(title))
			list += fmt.Sprintf("* [%s](%s) - written %s\n", inline(clip(name)), file, dayOf(refreshed))
		}
		w.file(g.Dir+"/pages/index.md", list)
	}
}

func aboutLink(title string) string { return "\nProject: [" + title + "](../about.md)\n" }

func (x *Export) writeObservations(w *writer, g *Group, title string) {
	dir := g.Dir + "/observations"
	w.mkdir(dir)
	type entry struct {
		at   time.Time
		file string
		line string
	}
	entries := make([]entry, 0, len(g.obs))
	for _, m := range g.obs {
		if w.stopped() {
			return
		}
		srcs := x.sources(m)
		at := eventDate(m, srcs)
		label := labels(at, x.kindsOf(m, srcs))
		file := safeName(m.ID) + ".md"
		w.file(dir+"/"+file, x.observation(m, srcs, at, title))
		entries = append(entries, entry{at, file, fmt.Sprintf("* [%s](%s) - %s\n", inline(clip(m.Text)), file, label)})
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return b.at.Compare(a.at) }) // then by id, as read
	var b strings.Builder
	b.WriteString("# Observations of " + title + "\n")
	month := ""
	for _, e := range entries {
		m := "No date"
		if !e.at.IsZero() {
			m = e.at.Format("2006-01")
		}
		if m != month {
			b.WriteString("\n# " + m + "\n\n")
			month = m
		}
		b.WriteString(e.line)
	}
	w.file(dir+"/index.md", b.String())
}

// kindsOf are the kinds (decision, pitfall…) of the facts m was drawn from.
func (x *Export) kindsOf(m hindsight.Memory, srcs []source) []string {
	sets := [][]string{m.Tags}
	for _, s := range srcs {
		sets = append(sets, s.Tags)
	}
	kinds, _ := recall.KindsOf(sets...)
	return x.showAll(kinds)
}

func dayOf(t time.Time) string {
	if t.IsZero() {
		return "no date"
	}
	return t.UTC().Format(time.DateOnly)
}

func labels(at time.Time, kinds []string) string {
	return inline(strings.Join(append([]string{dayOf(at)}, kinds...), ", "))
}

// observation is one observation's file: its sources and dates in the
// frontmatter, then its text and its sources' texts.
func (x *Export) observation(m hindsight.Memory, srcs []source, at time.Time, title string) string {
	kinds := x.kindsOf(m, srcs)
	var f front
	f.add("type", "Observation")
	f.add("title", clip(m.Text))
	f.list("tags", x.showAll(m.Tags))
	f.list("kinds", kinds)
	f.add("date", stamp(at))
	f.add("mentioned_at", stamp(m.MentionedAt))
	f.add("occurred_start", stamp(hindsight.ServerTime(m.OccurredStart)))
	f.add("occurred_end", stamp(hindsight.ServerTime(m.OccurredEnd)))
	f.generated(m.UpdatedAt)
	if len(srcs) > 0 {
		f.b.WriteString("sources:\n")
	}
	var body strings.Builder
	body.WriteString(block(m.Text) + "\n" + labels(at, kinds) + "\n\n# Sources\n\n")
	for _, s := range srcs {
		resource, text := "hindsight:memory/"+escapePath(s.ID), s.Text
		switch {
		case s.gone:
			text = "no longer on the server"
		case s.elsewhere:
			text = "from another project, text left out"
		case s.DocumentID != "":
			resource = "hindsight:document/" + escapePath(x.show(s.DocumentID))
		}
		entry := []string{"id: " + quoted(s.ID), "resource: " + quoted(resource), "title: " + quoted(clip(text))}
		for _, d := range []struct{ key, value string }{
			{"last_modified", day(s.day())}, {"mentioned_at", stamp(s.MentionedAt)},
			{"occurred_start", stamp(hindsight.ServerTime(s.OccurredStart))}, {"occurred_end", stamp(hindsight.ServerTime(s.OccurredEnd))},
		} {
			if d.value != "" {
				entry = append(entry, d.key+": "+quoted(d.value))
			}
		}
		f.b.WriteString("  - {" + strings.Join(entry, ", ") + "}\n")
		if s.gone || s.elsewhere {
			fmt.Fprintf(&body, "* %s: %s (%s)\n", dayOf(s.day()), text, inline(s.ID))
			continue
		}
		own, _ := recall.KindsOf(s.Tags)
		fmt.Fprintf(&body, "* %s: %s", labels(s.day(), x.showAll(own)), inline(text))
		if s.DocumentID != "" {
			body.WriteString(" (document " + inline(x.show(s.DocumentID)) + ")")
		}
		body.WriteByte('\n')
	}
	if len(srcs) == 0 {
		body.WriteString("The server names none.\n")
	}
	return f.String() + body.String() + aboutLink(title)
}

// escapePath is an id as the end of a hindsight: address, readable.
func escapePath(id string) string {
	return strings.NewReplacer("%", "%25", " ", "%20", "#", "%23", "?", "%3F", "\n", "%0A").Replace(id)
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func day(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.DateOnly)
}

// front is a frontmatter being written: every value quoted, empty ones
// left out (the format reads an absent key as unknown).
type front struct{ b strings.Builder }

func (f *front) add(key, value string) {
	if value != "" {
		f.b.WriteString(key + ": " + quoted(value) + "\n")
	}
}

func (f *front) list(key string, values []string) {
	if len(values) == 0 {
		return
	}
	q := make([]string, len(values))
	for i, v := range values {
		q[i] = quoted(v)
	}
	f.b.WriteString(key + ": [" + strings.Join(q, ", ") + "]\n")
}

func (f *front) generated(at time.Time) {
	if !at.IsZero() {
		f.b.WriteString(`generated: {by: "process:hindsight", at: "` + stamp(at) + "\"}\n")
	}
}

func (f *front) String() string { return "---\n" + f.b.String() + "---\n\n" }
