package dashboard

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The cards of a page pack into columns, masonry-like: a short card leaves no
// hole beside a tall one, since each column fills on its own. Multi-column
// (CSS only) does it, in two columns: with two, both are always used, where
// three could leave the last one empty. A card is never split across two
// columns: it is one inline box (a block card lets its open popover run on
// into the next column), one per line, and a column may end after any card
// (orphans and widows 1). The margin under the last card of a column is
// taken back, and on a phone the cards are one column in page order.
func TestCardsPackIntoColumns(t *testing.T) {
	css := dashboardCSS(t)
	rules := cssRules(css)
	has := func(at, sel, prop, val string) bool {
		for _, r := range rules {
			if r.At == at && slices.Contains(r.Sel, sel) && slices.Contains(declValues(r, prop), val) {
				return true
			}
		}
		return false
	}
	for _, c := range []struct{ at, sel, prop, val string }{
		{"", ".cards", "columns", "2"},
		{"", ".cards", "column-gap", "var(--sp-5)"},
		{"", ".cards", "orphans", "1"},
		{"", ".cards", "widows", "1"},
		{"", ".cards", "margin-block-end", "calc(-1 * var(--sp-5))"},
		{"", ".cards > .card", "display", "inline-flex"},
		{"", ".cards > .card", "width", "100%"},
		{"", ".cards > .card", "vertical-align", "top"},
		{"", ".cards > .card", "break-inside", "avoid"},
		{"", ".cards > .card", "margin-block-end", "var(--sp-5)"},
		{narrow, ".cards", "columns", "auto"},
	} {
		if !has(c.at, c.sel, c.prop, c.val) {
			t.Errorf("%s %s { %s: %s } is missing", c.at, c.sel, c.prop, c.val)
		}
	}
	// Grid rows are what left the holes: no card container sets its display (a grid, a flex).
	for _, r := range rules {
		if slices.Contains(r.Sel, ".cards") && len(declValues(r, "display")) > 0 {
			t.Errorf("%s .cards sets its display: %s", r.At, r.Body)
		}
	}
	// Nothing else sets the display of a card: a block card would split, and let its popover run on.
	for _, r := range rules {
		for _, sel := range r.Sel {
			if lastCompoundIsCard(sel) && len(declValues(r, "display")) > 0 && sel != ".card" && (r.At != "" || sel != ".cards > .card") {
				t.Errorf("%s %s sets the display of a card: %s", r.At, sel, r.Body)
			}
		}
	}
	// The design's sheet carries the same .cards rules, word for word.
	ref, err := os.ReadFile("design/reference/dashboard.css")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cardsRules(rules), cardsRules(cssRules(string(ref))); !slices.Equal(got, want) || len(got) != 3 {
		t.Errorf("the .cards rules differ from design/reference/dashboard.css (or are not three):\nshipped   %q\nreference %q", got, want)
	}
}

// declValues are the values the rule gives prop, spaces collapsed: an exact
// match on them, unlike declStarts, tells columns: 2 from columns: 20.
func declValues(r cssRule, prop string) []string {
	re := regexp.MustCompile(`(?i)(?:^|[;\s])` + regexp.QuoteMeta(prop) + `\s*:\s*([^;]*)`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(r.Body, -1) {
		out = append(out, strings.Join(strings.Fields(m[1]), " "))
	}
	return out
}

var cardClass = regexp.MustCompile(`\.card(?:$|[^\w-])`)

// lastCompoundIsCard reports whether the selector's subject carries the class card.
func lastCompoundIsCard(sel string) bool {
	f := strings.FieldsFunc(sel, func(r rune) bool { return r == ' ' || r == '>' || r == '+' || r == '~' })
	return len(f) > 0 && cardClass.MatchString(f[len(f)-1])
}

// cardsRules are the rules naming .cards: at-rule, selectors and declarations.
func cardsRules(rules []cssRule) []string {
	var out []string
	for _, r := range rules {
		if strings.Contains(strings.Join(r.Sel, ","), ".cards") {
			out = append(out, r.At+" | "+strings.Join(r.Sel, ", ")+" | "+strings.Join(strings.Fields(r.Body), " "))
		}
	}
	return out
}

// Each page puts the cards that sat in row grids into one .cards container,
// in their page order, so they pack; the wide cards stay the page's width.
func TestPagesPackTheirCards(t *testing.T) {
	type page struct {
		name   string
		dev    bool
		groups [][]string // each group: the cards of one div.cards, in order
		wide   []string   // cards that are the page's width, children of main
	}
	for _, p := range []page{
		{"overview", false, [][]string{{"w-attention", "w-lately", "w-glance", "w-helped"}}, []string{"w-calendar"}},
		{"quality", false, [][]string{{"w-used-turn_rate", "w-outcomes", "w-reported", "w-recall-hit_rate", "w-recall-empty_reasons", "w-search-rate"}}, nil},
		{"quality", true, [][]string{
			{"w-used-turn_rate", "w-outcomes", "w-reported", "w-recall-hit_rate", "w-recall-empty_reasons", "w-search-rate"},
			{"w-injection-contradicted", "w-boost-set_changed", "w-stopcheck-block_yield", "w-language-test"},
		}, []string{"w-ranking"}},
		{"cost", false, [][]string{{"w-context-per_session", "w-context-split", "w-recall-latency", "w-extraction-tokens", "w-memory-yield"}}, nil},
		{"cost", true, [][]string{{"w-context-per_session", "w-context-split", "w-recall-latency", "w-extraction-tokens", "w-memory-yield", "w-extraction-per_session"}}, nil},
		{"bank", false, [][]string{{"w-bank-growth", "w-bank-by_project", "w-bank-consolidation", "w-notes-stored", "w-bank-churn", "w-imports-sent"}}, []string{"w-review"}},
		{"bank", true, [][]string{
			{"w-bank-growth", "w-bank-by_project", "w-bank-consolidation", "w-notes-stored", "w-bank-churn", "w-imports-sent"},
			{"w-bank-active_share", "w-shows-concentration"},
		}, []string{"w-review"}},
		{"memory", false, [][]string{{"w-memory-rank", "w-memory-do"}}, []string{"w-memory-origin", "w-memory-strip"}},
		{"project", false, [][]string{{"w-project-top-used", "w-project-never-used"}}, []string{"w-project-sessions"}},
		{"releases", true, [][]string{{"w-releases-settings", "w-releases-replay"}}, []string{"w-releases-compare", "w-releases", "w-releases-used"}},
		{"pipeline", false, [][]string{
			{"w-pipeline-flow", "w-local-backlog", "w-server-queue", "w-server-extraction_delay"},
			{"w-hooks-failures", "w-jobs-last_run"},
		}, []string{"w-pipeline-time_to_recall"}},
	} {
		n := pageNode(t, p.name, p.dev, nil)
		for _, g := range p.groups {
			box := cardOf(t, n, g[0]).Parent
			if box.Name != "div" || box.attr("class") != "cards" {
				t.Errorf("%s (dev %v): %s sits in <%s class=%q>, want div.cards", p.name, p.dev, g[0], box.Name, box.attr("class"))
				continue
			}
			var got []string
			for _, c := range box.Kids {
				if c.Name == "section" && strings.Contains(c.attr("class"), "card") {
					got = append(got, c.attr("aria-labelledby"))
				} else if c.Name != "" {
					t.Errorf("%s (dev %v): div.cards holds a <%s>, not a card", p.name, p.dev, c.Name)
				}
			}
			if !slices.Equal(got, g) {
				t.Errorf("%s (dev %v): div.cards holds %v, want %v", p.name, p.dev, got, g)
			}
		}
		for _, id := range p.wide {
			if par := cardOf(t, n, id).Parent; par.Name != "main" {
				t.Errorf("%s (dev %v): %s sits in <%s class=%q>, want main", p.name, p.dev, id, par.Name, par.attr("class"))
			}
		}
	}
}
