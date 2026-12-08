//go:build sandbox

package sandbox

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/temporalset"
)

// serverRecencyAlpha is HINDSIGHT_API_RECENCY_ALPHA's default, which
// backsight leaves as it is: the server's final score is the reranker's
// times 1 + alpha × (recency − 0.5) (times the temporal and proof
// factors, neutral on raw facts and on a query naming no date).
const serverRecencyAlpha = 0.2

// The ranking variants the date tie-break was chosen among (decision
// 0096 §3): today's order, the tie-break at margins 0.001, 0.01 and
// 0.03, the server's final score, and blends of the reranker score with
// the server's recency term, each on the temporal set and checked
// against the recorded baseline. It only logs its table, for a ranking
// change to be weighed again (after a Hindsight bump, say): run it with
// TEMPORAL_VARIANTS=1 through scripts/sandbox.sh.
func TestTemporalSetVariants(t *testing.T) {
	if os.Getenv("TEMPORAL_VARIANTS") == "" {
		t.Skip("TEMPORAL_VARIANTS not set: the comparison is run by hand")
	}
	bank, stable, _ := temporalBank(t)
	cases := temporalset.Cases()
	base, err := temporalset.LoadBaseline()
	if err != nil {
		t.Fatal(err)
	}
	// The server's final score of every memory each case's query finds,
	// by case and id: the score is the query's.
	final := map[string]float64{}
	key := func(caseID, id string) string { return caseID + "\x00" + id }
	for _, c := range cases {
		for _, tags := range [][]string{nil, {"project:" + temporalset.Project}} {
			req := hindsight.RecallRequest{Query: c.Query, Types: []string{"world", "experience"}, Budget: "low", MaxTokens: recall.DefaultMaxTokens, Tags: tags}
			if tags != nil {
				req.TagsMatch = "any_strict"
			}
			hits, err := stable.Recall(context.Background(), bank, req)
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range hits {
				final[key(c.ID, h.ID)] = h.Scores.Final
			}
		}
	}
	// every candidate, for the variants that order them again
	all := temporalRankings(t, &recall.Engine{Client: stable, Bank: bank, Timeout: 5 * time.Minute}, 0)
	recency := func(caseID string, h recall.Hit) float64 {
		f, ok := final[key(caseID, h.ID)]
		if !ok || h.Reranker == 0 {
			t.Fatalf("%s: no final score for %s", caseID, h.ID)
		}
		return (f/h.Reranker-1)/serverRecencyAlpha + 0.5
	}
	// The recency read back from the final score is the server's linear
	// decay of the memory's date (365 days, from 1 to 0.1): else a
	// temporal or proof factor is in it, and the blends read noise.
	now := time.Now()
	worst := 0.0
	for id, hits := range all {
		for _, h := range hits {
			want := math.Max(0.1, 1-now.Sub(h.Date).Hours()/24/365)
			worst = math.Max(worst, math.Abs(recency(id, h)-want))
		}
	}
	t.Logf("recency read from the final score vs the date's linear decay: at most %.4f apart", worst)

	reorder := func(score func(caseID string, h recall.Hit) float64) map[string][]temporalset.Ranked {
		out := map[string][]temporalset.Ranked{}
		for id, hits := range all {
			hits = slices.Clone(hits)
			slices.SortFunc(hits, func(a, b recall.Hit) int {
				if c := cmp.Compare(score(id, b), score(id, a)); c != 0 {
					return c
				}
				return strings.Compare(a.ID, b.ID)
			})
			var ranked []temporalset.Ranked
			for _, h := range hits[:min(10, len(hits))] {
				ranked = append(ranked, temporalset.Ranked{Text: h.Text, Score: round4(score(id, h)), Reranker: h.Reranker})
			}
			out[id] = ranked
		}
		return out
	}
	type variant struct {
		name   string
		report temporalset.Report
	}
	var variants []variant
	for _, margin := range []float64{0, 0.001, 0.01, 0.03} {
		eng := recall.Engine{Client: stable, Bank: bank, Timeout: 5 * time.Minute, DateTiebreak: margin}
		rankings := map[string][]temporalset.Ranked{}
		for id, hits := range temporalRankings(t, &eng, 10) {
			rankings[id] = asRanked(hits)
		}
		name := fmt.Sprintf("date tie-break %v", margin)
		if margin == 0 {
			name = "today (reranker, then id)"
		}
		variants = append(variants, variant{name, temporalset.EvaluateTiebreak(cases, rankings, margin)})
	}
	variants = append(variants, variant{"server final score", temporalset.Evaluate(cases, reorder(func(id string, h recall.Hit) float64 {
		return final[key(id, h.ID)] + h.Score - h.Reranker
	}))})
	for _, w := range []float64{0.02, 0.05, 0.1} {
		variants = append(variants, variant{fmt.Sprintf("blend reranker + %v x recency", w),
			temporalset.Evaluate(cases, reorder(func(id string, h recall.Hit) float64 { return h.Score + w*recency(id, h) }))})
	}
	var table strings.Builder
	fmt.Fprintf(&table, "%-34s %-16s %-15s %-8s %s\n", "variant", "current-first@1", "stale-in-top-3", "decided", "gate against the baseline")
	for _, v := range variants {
		verdict := "passes"
		if v.report.CurrentFirstAt1 <= base.CurrentFirstAt1 {
			verdict = "fails: current-first@1 not above the baseline's"
		}
		if fails := temporalset.Check(v.report, base); len(fails) > 0 {
			verdict = "fails: " + strings.Join(fails, "; ")
		}
		fmt.Fprintf(&table, "%-34s %-16.4f %-15.4f %-8d %s\n", v.name, v.report.CurrentFirstAt1, v.report.StaleInTop3, v.report.Decided, verdict)
	}
	t.Logf("ranking variants on the temporal set (baseline: current-first@1 %.4f, stale-in-top-3 %.4f):\n%s", base.CurrentFirstAt1, base.StaleInTop3, table.String())
	for _, v := range variants {
		t.Logf("%s:\n%s", v.name, v.report.Table())
	}
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
