package okfexport

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/recall"
)

// Options choose and describe what is exported.
type Options struct {
	Projects   []string // only these; empty (and no Pool): everything
	Pool       bool     // the pool every project shares, whichever its aliases
	Transverse []string // that pool's aliases
}

// UnknownProjectError: a project asked for that the memory does not hold.
type UnknownProjectError struct{ Name string }

func (e UnknownProjectError) Error() string {
	return fmt.Sprintf("the memory holds no project %q", e.Name)
}

// The folders of the memories that are not of one project. Projects are
// under projectsDir, so none can take these names.
const (
	projectsDir = "projects"
	severalDir  = "several-projects"
	noneDir     = "no-project"
)

// Group is one folder of the export: a project, the memories whose tags
// name several, or those with none.
type Group struct {
	// Project: the project's name, a secret in it masked; "" for the two
	// other folders.
	Project      string `json:"project,omitempty"`
	Dir          string `json:"dir"`
	Observations int    `json:"observations"`
	Pages        int    `json:"pages"`
	// FactsLeftOut: facts no observation of the export shows, so that are
	// in no file. PagesBlank: pages the server has not written yet.
	FactsLeftOut int `json:"facts_left_out,omitempty"`
	PagesBlank   int `json:"pages_blank,omitempty"`

	raw   string // the project's name as tagged, never shown
	title string
	note  string // what about.md says of it
	obs   []hindsight.Memory
	pages []hindsight.MentalModel
}

// Report is what an export holds, and what it leaves out.
type Report struct {
	Groups       []*Group `json:"groups"`
	Observations int      `json:"observations"`
	Pages        int      `json:"pages"`
	FactsLeftOut int      `json:"facts_left_out"`
	PagesBlank   int      `json:"pages_blank"`
	// SourcesGone: source facts the server no longer lists (retired or
	// deleted); SourcesElsewhere: of another project. Both are exported as
	// an id alone, the second with its dates.
	SourcesGone      int `json:"sources_gone"`
	SourcesElsewhere int `json:"sources_elsewhere"`
	// WithoutSources: observations the server gave no source for.
	WithoutSources int `json:"without_sources"`
	// Masked: the memories and pages whose text held a secret, masked.
	Masked int `json:"masked"`
	// Files and Bytes written; 0 for a plan.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// Export is a memory sorted into folders, ready to write.
type Export struct {
	Report
	limited bool // only some projects
	facts   map[string]hindsight.Memory
	// texts: the text to show of each fact an observation shows, masked.
	texts map[string]string
	names map[string]masked // what show answered
}

// projectsIn are the projects tags name, each once, sorted.
func projectsIn(tags []string) []string {
	var out []string
	for _, t := range tags {
		if p, ok := strings.CutPrefix(t, "project:"); ok && p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type groupKey struct {
	several bool
	project string // as tagged: two names never share a group
}

func keyOf(tags []string) groupKey {
	switch ps := projectsIn(tags); len(ps) {
	case 0:
		return groupKey{}
	case 1:
		return groupKey{project: ps[0]}
	default:
		return groupKey{several: true}
	}
}

func (x *Export) newGroup(k groupKey, transverse []string) *Group {
	switch {
	case k.several:
		return &Group{Dir: severalDir, title: "Several projects", note: "Memories whose tags name more than one project: each file lists them, and they are in no project's folder."}
	case k.project == "":
		return &Group{Dir: noneDir, title: "No project", note: "Memories with no project tag."}
	}
	name := x.show(k.project)
	g := &Group{Project: name, raw: k.project, Dir: projectsDir + "/" + safeNameOf(name, k.project), title: name, note: "What the memory holds of this project."}
	if slices.Contains(transverse, k.project) {
		g.note = "The memory every project shares."
	}
	return g
}

// choose is the set of the projects opt asks for, as tagged, nil for the
// whole memory.
func choose(b *Bank, opt Options) (map[string]bool, error) {
	if len(opt.Projects) == 0 && !opt.Pool {
		return nil, nil
	}
	known := map[string]bool{}
	add := func(tags []string) {
		for _, p := range projectsIn(tags) {
			known[p] = true
		}
	}
	for _, m := range b.Observations {
		add(m.Tags)
	}
	for _, f := range b.Facts {
		add(f.Tags)
	}
	for _, p := range b.Pages {
		add(p.Tags)
	}
	chosen := map[string]bool{}
	for _, name := range opt.Projects {
		if !known[name] {
			return nil, UnknownProjectError{name}
		}
		chosen[name] = true
	}
	if opt.Pool {
		held := slices.DeleteFunc(slices.Clone(opt.Transverse), func(a string) bool { return !known[a] })
		if len(held) == 0 {
			return nil, UnknownProjectError{strings.Join(opt.Transverse, ", ")}
		}
		for _, a := range held {
			chosen[a] = true
		}
	}
	return chosen, nil
}

// New sorts b, which it leaves as it is, into the export's folders, and
// masks the secrets of what they show. progress, when not nil, is told what
// takes long.
func New(ctx context.Context, b *Bank, opt Options, progress func(string)) (*Export, error) {
	chosen, err := choose(b, opt)
	if err != nil {
		return nil, err
	}
	x := &Export{limited: chosen != nil, facts: b.Facts, texts: map[string]string{}, names: map[string]masked{}}
	groups := map[groupKey]*Group{}
	// group is nil for what a limited export leaves out.
	group := func(k groupKey) *Group {
		if x.limited && (k.project == "" || !chosen[k.project]) {
			return nil
		}
		if groups[k] == nil {
			groups[k] = x.newGroup(k, opt.Transverse)
		}
		return groups[k]
	}
	for p := range chosen { // also one that only memories of several projects name
		group(groupKey{project: p})
	}
	for _, m := range b.Observations {
		if g := group(keyOf(m.Tags)); g != nil {
			g.obs = append(g.obs, m)
		}
	}
	for _, p := range b.Pages {
		switch g := group(keyOf(p.Tags)); {
		case g == nil:
		case strings.TrimSpace(clean(p.Content)) == "":
			g.PagesBlank++
		default:
			g.pages = append(g.pages, p)
		}
	}
	if progress != nil {
		progress("looking for secrets in the texts") // most of the time spent here: under a minute for 40,000
	}
	for _, g := range groups {
		if err := x.mask(ctx, g); err != nil {
			return nil, err
		}
	}
	for id, f := range b.Facts {
		if _, shown := x.texts[id]; !shown {
			if g := group(keyOf(f.Tags)); g != nil {
				g.FactsLeftOut++
			}
		}
	}
	x.Groups = slices.AppendSeq([]*Group{}, maps.Values(groups))
	slices.SortFunc(x.Groups, func(a, b *Group) int { // projects first, by name
		return cmp.Or(cmp.Compare(b2i(a.raw == ""), b2i(b.raw == "")), strings.Compare(a.raw, b.raw), strings.Compare(a.Dir, b.Dir))
	})
	for _, g := range x.Groups {
		g.Observations, g.Pages = len(g.obs), len(g.pages)
		x.Observations += g.Observations
		x.Pages += g.Pages
		x.FactsLeftOut += g.FactsLeftOut
		x.PagesBlank += g.PagesBlank
	}
	return x, nil
}

// mask masks the secrets in the texts g shows, its facts' included, and
// counts what it finds of their sources. A memory or page in which anything
// shown held a secret counts once.
func (x *Export) mask(ctx context.Context, g *Group) error {
	for i := range g.pages {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := &g.pages[i]
		text := maskText(p.Content)
		p.Content = text.shown
		x.Masked += b2i(text.secret || x.holdsSecret(append([]string{p.ID, p.Name}, p.Tags...)))
	}
	for i := range g.obs {
		if err := ctx.Err(); err != nil {
			return err
		}
		m := &g.obs[i]
		text := maskText(m.Text)
		m.Text = text.shown
		x.Masked += b2i(text.secret || x.holdsSecret(m.Tags))
		srcs := x.sources(*m)
		x.WithoutSources += b2i(len(srcs) == 0)
		for _, s := range srcs {
			x.SourcesGone += b2i(s.gone)
			x.SourcesElsewhere += b2i(s.elsewhere)
			if _, done := x.texts[s.ID]; done || s.gone || s.elsewhere {
				continue
			}
			text := maskText(x.facts[s.ID].Text)
			x.texts[s.ID] = text.shown
			x.Masked += b2i(text.secret || x.holdsSecret(append([]string{s.DocumentID}, s.Tags...)))
		}
	}
	return nil
}

// show is a name of the memory (a project, a page, a tag, a document's id)
// as the files show it: the secrets in it masked. Kept: names repeat.
func (x *Export) show(name string) string {
	m, ok := x.names[name]
	if !ok {
		m = maskText(name)
		x.names[name] = m
	}
	return m.shown
}

func (x *Export) holdsSecret(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		x.show(n)
		return x.names[n].secret
	})
}

// showAll is show of each, sorted, each once.
func (x *Export) showAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = x.show(n)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// source is one fact an observation was drawn from.
type source struct {
	hindsight.Memory
	gone      bool // the server no longer lists it: its id is all there is
	elsewhere bool // of another project: its text stays out of this folder
}

// sources are m's source facts, oldest first, each once.
func (x *Export) sources(m hindsight.Memory) []source {
	own := projectsIn(m.Tags)
	ids := slices.Clone(m.SourceMemoryIDs)
	slices.Sort(ids)
	var out []source
	for _, id := range slices.Compact(ids) {
		f, ok := x.facts[id]
		f.ID = id
		s := source{Memory: f, gone: !ok}
		s.Text = x.texts[id] // "" until mask has read it: never the raw one
		for _, p := range projectsIn(f.Tags) {
			s.elsewhere = s.elsewhere || !slices.Contains(own, p)
		}
		out = append(out, s)
	}
	slices.SortStableFunc(out, func(a, b source) int { return a.day().Compare(b.day()) })
	return out
}

// day is when the fact was said, else when it happened.
func (s source) day() time.Time {
	if !s.MentionedAt.IsZero() {
		return s.MentionedAt
	}
	return hindsight.ServerTime(s.OccurredStart)
}

// eventDate is the date recall shows for m, zero when it has none.
func eventDate(m hindsight.Memory, srcs []source) time.Time {
	var newest time.Time
	for _, s := range srcs {
		if t := hindsight.ServerTime(s.OccurredStart); t.After(newest) {
			newest = t
		}
	}
	at, _ := recall.EventDate(hindsight.ServerTime(m.OccurredStart), newest, m.MentionedAt)
	return at.UTC()
}
