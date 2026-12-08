package chart

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// tokensK writes a count as the dashboard writes tokens past 100,000:
// thousands with a separator, then " k tokens" ("12,346 k tokens").
func tokensK(v float64) string {
	s := strconv.FormatFloat(v/1000, 'f', 0, 64)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s + " k tokens"
}

var (
	reViewBox = regexp.MustCompile(`viewBox="0 0 (\d+) \d+"`)
	reTick    = regexp.MustCompile(`<text class="ta-e" x="([\d.-]+)" y="[\d.-]+">([^<]*)</text>`)
	reGrid    = regexp.MustCompile(`<line class="gl" x1="([\d.-]+)"`)
	reHit     = regexp.MustCompile(`<rect class="hit" x="([\d.-]+)"`)
)

// notoWidth is the width of s in Noto Sans at 12 px, the dashboard's
// system-ui here, as headless Chrome measured it (getComputedTextLength),
// rounded up: a space (no-break and narrow no-break too), a comma or a
// period 3.3, "i" and "l" 3.2, "t" 4.4, "r" 5, "m" 11.3, "w" 9.5, "%" 10,
// a digit 6.9, any other lowercase letter 7.5.
func notoWidth(s string) float64 {
	var w float64
	for _, r := range s {
		switch r {
		case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			w += 6.9
		case ' ', '\u00a0', '\u202f', ',', '.':
			w += 3.3
		case 'i', 'l':
			w += 3.2
		case 't':
			w += 4.4
		case 'r':
			w += 5
		case 'm':
			w += 11.3
		case 'w':
			w += 9.5
		case '%':
			w += 10
		default:
			w += 7.5
		}
	}
	return w
}

// checkTicks asserts every value-axis label of out lies inside the viewBox
// at its width in the dashboard's font, ends before the plot starts, and the
// plot itself starts after the labels.
func checkTicks(t *testing.T, name, out string, want int) {
	t.Helper()
	vb := reViewBox.FindStringSubmatch(out)
	if vb == nil {
		t.Fatalf("%s: no viewBox: %.300s", name, out)
	}
	w := num(t, vb[1])
	grid := reGrid.FindStringSubmatch(out)
	if grid == nil {
		t.Fatalf("%s: no gridline", name)
	}
	plot := num(t, grid[1])
	ticks := reTick.FindAllStringSubmatch(out, -1)
	if len(ticks) != want {
		t.Fatalf("%s: %d tick labels, want %d", name, len(ticks), want)
	}
	for _, m := range ticks {
		x, width := num(t, m[1]), notoWidth(m[2])
		if x-width < 0 || x > w {
			t.Errorf("%s: tick %q spans %.1f to %.1f, outside the 0 to %.0f viewBox", name, m[2], x-width, x, w)
		}
		if x >= plot {
			t.Errorf("%s: tick %q ends at %.1f, inside the plot starting at %.1f", name, m[2], x, plot)
		}
	}
	for _, h := range reHit.FindAllStringSubmatch(out, -1) {
		if hx := num(t, h[1]); hx < plot-0.05 {
			t.Errorf("%s: a hit rect starts at %.1f, left of the plot at %.1f", name, hx, plot)
			break
		}
	}
}

// Large token counts give tick labels wider than the default margin: each
// chart with a value axis makes room for them (#375).
func TestYTickLabelsStayInsideTheSVG(t *testing.T) {
	x := []string{"Oct 1", "Oct 2", "Oct 3", "Oct 4"}
	big := []*float64{p(12345678), p(3000000), p(800000), p(9000000)}
	stack := Stack{Label: "Tokens", Size: Half, XName: "Day", X: x, Fmt: tokensK, Empty: "none",
		Parts: []Series{{Name: "saving notes", Class: "f-seq1", Y: ys(big...)}, {Name: "other", Class: "f-neutral", Y: ys(p(1), p(2), p(3), p(4))}}}
	checkTicks(t, "stacked bars", string(stack.Bars()), 5)
	checkTicks(t, "stacked area", string(stack.Area()), 5)

	line := Line{Label: "Tokens", Size: Half, XName: "Day", X: x, Fmt: tokensK, Empty: "none",
		Series: []Series{{Name: "Tokens", Class: "s-used", Y: ys(big...)}}}
	checkTicks(t, "line", string(line.HTML()), 5)

	hist := Hist{Label: "Sessions", Size: Half, XName: "Size", Fmt: tokensK, Empty: "none",
		Bins: []Bin{{"0", 12345678}, {"1 k", 400000}, {"2 k", 5}}}
	checkTicks(t, "histogram", string(hist.HTML()), 5)

	rb := rbChart(rbDays()...)
	rb.Fmt = func(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) + " milliseconds" }
	checkTicks(t, "range bars", string(rb.HTML()), len(rbTicks))
}

// textWidth never reads a label narrower than the font draws it, or the
// margin it sets would clip the label again; and it stays close, so a
// label is not given room far beyond its width.
func TestTextWidthCoversTheFont(t *testing.T) {
	for _, s := range []string{"0 tokens", "5,000 k tokens", "20,000 k tokens", "20\u202f000 k tokens", "12,346 k chars", "10.0 s", "100 ms", "100 %", "1.5 h", "30 min", "0123456789"} {
		got, font := textWidth(s), notoWidth(s)
		if got < font {
			t.Errorf("textWidth(%q) = %.1f, under its %.1f in the font", s, got, font)
		}
		if got > 1.2*font {
			t.Errorf("textWidth(%q) = %.1f, far over its %.1f in the font", s, got, font)
		}
	}
	// A wider fallback font: DejaVu Sans draws the ten digits 76.4 wide, "20,000 k tokens" 96.4.
	for s, dejaVu := range map[string]float64{"0123456789": 76.4, "20,000 k tokens": 96.4} {
		if got := textWidth(s); got < dejaVu {
			t.Errorf("textWidth(%q) = %.1f, under its %.1f in DejaVu Sans", s, got, dejaVu)
		}
	}
	// A CJK or full-width glyph is a full 12-unit em.
	for _, s := range []string{"万", "１２", "１０ 万"} {
		if got, em := textWidth(s), 12*float64(len([]rune(strings.ReplaceAll(s, " ", "")))); got < em {
			t.Errorf("textWidth(%q) = %.1f, under its %.1f of full-width glyphs", s, got, em)
		}
	}
}

// An absurd label takes at most half the svg: the plot keeps the other half.
func TestAxisLeftIsCappedAtHalfTheWidth(t *testing.T) {
	long := strings.Repeat("9", 200)
	if got := axisLeft([]string{long}, 560); got != 280 {
		t.Errorf("axisLeft of a 200-digit label on 560 = %v, want 280", got)
	}
	if got := axisLeft([]string{"1"}, 560); got != plotL {
		t.Errorf("axisLeft of a short label = %v, want %v", got, plotL)
	}
	c := Stack{Label: "L", Size: Half, X: []string{"a", "b"}, Fmt: func(float64) string { return long }, Empty: "none",
		Parts: []Series{{Name: "n", Class: "f-seq1", Y: ys(p(1), p(2))}}}
	out := string(c.Bars())
	if g := reGrid.FindStringSubmatch(out); g == nil || num(t, g[1]) != 280 {
		t.Errorf("gridline %v, want the plot from 280", g)
	}
}

// Short labels keep the default margin: the plot of a percent chart does not move.
func TestShortTickLabelsKeepTheDefaultMargin(t *testing.T) {
	out := string(usedLine([]string{"a", "b"}, p(0.5), p(0.25)).HTML())
	if !strings.Contains(out, `<line class="gl" x1="44.0"`) || !strings.Contains(out, `<text class="ta-e" x="38" `) && !strings.Contains(out, `<text class="ta-e" x="38.0" `) {
		t.Errorf("short labels moved the plot: %.400s", out)
	}
}
