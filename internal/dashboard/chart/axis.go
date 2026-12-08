package chart

import (
	"math"
	"strconv"
	"strings"
	"unicode"
)

// tickGap is the room between the end of a value-axis label and the plot.
const tickGap = 6.0

// textWidth is an upper bound of the width of s in the 12-unit chart text:
// each character at or above its width in the dashboard's fonts (Noto Sans
// at 12 px: digits 6.9, "n" 7.4, "m" 11.2, "%" 10, a space or a comma 3.2;
// digits 7.6 in DejaVu Sans, a fallback; a CJK or full-width glyph 12).
func textWidth(s string) float64 {
	var w float64
	for _, r := range s {
		switch {
		case r >= 0x2E80: // CJK, Hangul, full-width forms
			w += 12.5
		case r >= '0' && r <= '9':
			w += 7.7
		case strings.ContainsRune(" .,:;'!|ijl\u00a0\u2009\u202f", r):
			w += 3.5
		case strings.ContainsRune("frt", r):
			w += 5
		case r == '%':
			w += 10.5
		case strings.ContainsRune("mwMW@—", r):
			w += 12
		case unicode.IsUpper(r):
			w += 9
		default:
			w += 7.5
		}
	}
	return w
}

// axisLeft is the left edge of the plot in an svg width wide: plotL, or
// further right when the widest value-axis label needs the room to stay
// inside the svg, but never past the middle, so the plot keeps half. A
// whole number, so the labels' x stays whole.
func axisLeft(labels []string, width float64) float64 {
	var w float64
	for _, s := range labels {
		w = math.Max(w, textWidth(s))
	}
	return math.Min(math.Max(plotL, math.Ceil(w+tickGap)), math.Floor(width/2))
}

// quarterTicks are the labels of the five gridlines 0, top/4 ... top.
func quarterTicks(n Num, top float64) []string {
	out := make([]string, 5)
	for g := range out {
		out[g] = n.format(top / 4 * float64(g))
	}
	return out
}

// tick writes a value-axis label at height gy, ending tickGap left of the plot.
func tick(b *strings.Builder, left, gy float64, label string) {
	b.WriteString(`<text class="ta-e" x="` + strconv.Itoa(int(left-tickGap)) + `" y="` + f(gy+4) + `">` + esc(label) + `</text>`)
}
