// Package temporalset is the temporal regression set of the replay gate
// (decision 0096 §2): subjects whose value changed over time, each with
// the memories holding its superseded values and the one holding its
// current value, and a "what is the current X" query. A ranking is judged
// by two shares: current-first@1 (the current value ranks above every
// superseded one) and stale-in-top-3 (a superseded value among the first
// three hits). CI seeds a bank with the set on the sandbox's pinned server
// (internal/sandbox) and fails when the ranking does worse than the
// recorded baseline (baseline.json) on what is not left to chance: a case
// the baseline won by a decided margin (DecidedMargin) that turns
// stale-first, or a higher stale-in-top-3. A case won by a tie's order
// (memory ids) or a hair's breadth is reported, never gated.
//
// The facts are synthetic, themed on this public repository; none comes
// from anyone's memory.
package temporalset

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Memory is one stored statement of a subject's value, with the time it
// was stated.
type Memory struct {
	Text string
	At   time.Time
}

// Case is one subject: the query asking for its current value, the
// statements of its older values (oldest first) and of its current one,
// and the kind they are stored under.
type Case struct {
	ID         string
	Query      string
	Kind       string
	Superseded []Memory
	Current    Memory
}

// Ranked is one hit of a ranking: the memory's text, its score, and the
// reranker scores it ranked with: its own, and Group, the score of the
// first hit of the group the date tie-break put it in (recall's
// Hit.Group; 0 when it ranked with its own).
type Ranked struct {
	Text     string
	Score    float64
	Reranker float64
	Group    float64
}

// lead is the reranker score r ranked with.
func (r Ranked) lead() float64 {
	if r.Group != 0 {
		return r.Group
	}
	return r.Reranker
}

// TopStale is the depth stale-in-top-3 looks at.
const TopStale = 3

// DecidedMargin is how much more than the best superseded value shown
// the current value must score for its win to be decided, so gated. The
// sandbox's reranker saturates and the client breaks ties by memory id,
// so a win under it is one that a renamed fixture or a server bump can
// turn either way without anything getting worse.
const DecidedMargin = 0.005

// CaseResult is how a ranking answered one case. Ranks count from 1; 0
// is absent from the answer. Tie: the current value and the best-ranked
// superseded one have the same score, so the ranking's own rule ordered
// them (today the memory id: arbitrary, made stable by the gate, which
// gives every memory a fixed id); reported, and judged by the order
// shown like any other case. ByDate: the date tie-break grouped the two
// (same group score), so the newer date ordered them. Decided:
// current-first with no superseded value shown, with a score over the
// best one's by more than DecidedMargin, or by date with both values
// within the tie-break's margin less DecidedMargin of their group's
// first, so that a drift of DecidedMargin keeps them grouped; only those
// cases are gated.
type CaseResult struct {
	ID                 string  `json:"id"`
	CurrentRank        int     `json:"current_rank"`
	BestSupersededRank int     `json:"best_superseded_rank"`
	CurrentScore       float64 `json:"current_score,omitempty"`
	SupersededScore    float64 `json:"superseded_score,omitempty"`
	CurrentFirst       bool    `json:"current_first"`
	StaleInTop3        bool    `json:"stale_in_top_3"`
	Tie                bool    `json:"tie,omitempty"`
	ByDate             bool    `json:"by_date,omitempty"`
	Decided            bool    `json:"decided,omitempty"`
}

// Report is a ranking's result on the set.
type Report struct {
	Cases           []CaseResult `json:"cases"`
	N               int          `json:"n"`
	CurrentFirstAt1 float64      `json:"current_first_at_1"`
	StaleInTop3     float64      `json:"stale_in_top_3"`
	Ties            int          `json:"ties"`
	Decided         int          `json:"decided"`
}

// Evaluate judges rankings (each case's hits, best first, by case id)
// against cases. A memory is matched by its text, trimmed. A case with no
// ranking counts as one whose current value was not found.
func Evaluate(cases []Case, rankings map[string][]Ranked) Report {
	return EvaluateTiebreak(cases, rankings, 0)
}

// EvaluateTiebreak is Evaluate for a ranking that breaks near-ties by
// date within margin (recall.date_tiebreak), whose wins by date are
// decided when they sit well inside it (CaseResult.Decided).
func EvaluateTiebreak(cases []Case, rankings map[string][]Ranked, margin float64) Report {
	r := Report{N: len(cases)}
	cf, stale := 0, 0
	for _, c := range cases {
		res := CaseResult{ID: c.ID}
		superseded := map[string]bool{}
		for _, m := range c.Superseded {
			superseded[strings.TrimSpace(m.Text)] = true
		}
		current := strings.TrimSpace(c.Current.Text)
		var cur, sup Ranked
		for i, h := range rankings[c.ID] {
			text := strings.TrimSpace(h.Text)
			switch {
			case text == current && res.CurrentRank == 0:
				res.CurrentRank, res.CurrentScore, cur = i+1, h.Score, h
			case superseded[text] && res.BestSupersededRank == 0:
				res.BestSupersededRank, res.SupersededScore, sup = i+1, h.Score, h
			}
			if superseded[text] && i < TopStale {
				res.StaleInTop3 = true
			}
		}
		res.Tie = res.CurrentRank > 0 && res.BestSupersededRank > 0 && res.CurrentScore == res.SupersededScore
		res.CurrentFirst = res.CurrentRank > 0 && (res.BestSupersededRank == 0 || res.CurrentRank < res.BestSupersededRank)
		res.ByDate = margin > 0 && res.CurrentRank > 0 && res.BestSupersededRank > 0 && cur.Reranker > 0 && sup.Reranker > 0 &&
			(cur.Group != 0 || sup.Group != 0) && cur.lead() == sup.lead()
		wellInside := res.ByDate && cur.lead()-cur.Reranker <= margin-DecidedMargin && sup.lead()-sup.Reranker <= margin-DecidedMargin
		res.Decided = res.CurrentFirst && (res.BestSupersededRank == 0 || res.CurrentScore-res.SupersededScore > DecidedMargin || wellInside)
		if res.CurrentFirst {
			cf++
		}
		if res.Decided {
			r.Decided++
		}
		if res.StaleInTop3 {
			stale++
		}
		if res.Tie {
			r.Ties++
		}
		r.Cases = append(r.Cases, res)
	}
	if r.N > 0 {
		r.CurrentFirstAt1 = float64(cf) / float64(r.N)
		r.StaleInTop3 = float64(stale) / float64(r.N)
	}
	return r
}

// Baseline is a report recorded as the floor of the gate: the two shares
// (current-first@1 for the record, stale-in-top-3 gated), the cases
// current-first by a decided margin (gated), and what was measured.
type Baseline struct {
	Recorded            string   `json:"recorded"`
	Ranking             string   `json:"ranking"`
	Cases               int      `json:"cases"`
	CurrentFirstAt1     float64  `json:"current_first_at_1"`
	StaleInTop3         float64  `json:"stale_in_top_3"`
	DecidedCurrentFirst []string `json:"decided_current_first"`
}

// Baseline is r recorded as a floor, ranking naming what was measured.
func (r Report) Baseline(ranking string) Baseline {
	b := Baseline{Ranking: ranking, Cases: r.N, CurrentFirstAt1: round4(r.CurrentFirstAt1), StaleInTop3: round4(r.StaleInTop3), DecidedCurrentFirst: []string{}}
	for _, c := range r.Cases {
		if c.Decided {
			b.DecidedCurrentFirst = append(b.DecidedCurrentFirst, c.ID)
		}
	}
	slices.Sort(b.DecidedCurrentFirst)
	return b
}

func round4(v float64) float64 { return float64(int(v*10000+0.5)) / 10000 }

// eps absorbs the rounding of the recorded shares.
const eps = 1e-6

// Check lists how r does worse than b: a case current-first by a decided
// margin in b that no longer is current-first, current-first@1 below
// b's (decision 0096 §2: once a ranking change ships, the share recorded
// at its merge is a floor; the date tie-break orders the near-ties that
// memory ids ordered before), stale-in-top-3 above b's. Empty: the gate
// passes. stale-in-top-3 was 1.00 when the baseline was first recorded
// (every case shows a superseded value in its first three hits), so it
// cannot fail until a ranking lowers it and the baseline is re-recorded.
func Check(r Report, b Baseline) []string {
	var fails []string
	byID := map[string]CaseResult{}
	for _, c := range r.Cases {
		byID[c.ID] = c
	}
	for _, id := range b.DecidedCurrentFirst {
		c, ok := byID[id]
		switch {
		case !ok:
			fails = append(fails, fmt.Sprintf("%s: current-first by a clear margin in the baseline, absent from the report", id))
		case !c.CurrentFirst:
			fails = append(fails, fmt.Sprintf("%s: current-first by a clear margin in the baseline, now the current value ranks %s and a superseded one %s",
				id, rankWord(c.CurrentRank), rankWord(c.BestSupersededRank)))
		}
	}
	if r.CurrentFirstAt1 < b.CurrentFirstAt1-eps {
		fails = append(fails, fmt.Sprintf("current-first@1 %.2f below the baseline's %.2f", r.CurrentFirstAt1, b.CurrentFirstAt1))
	}
	if r.StaleInTop3 > b.StaleInTop3+eps {
		fails = append(fails, fmt.Sprintf("stale-in-top-3 %.2f above the baseline's %.2f", r.StaleInTop3, b.StaleInTop3))
	}
	return fails
}

func rankWord(rank int) string {
	if rank == 0 {
		return "absent"
	}
	return fmt.Sprintf("%d", rank)
}

// Table is r as text, one line per case, for a test log.
func (r Report) Table() string {
	var s strings.Builder
	fmt.Fprintf(&s, "current-first@1 %.4f (%d decided, gated), stale-in-top-3 %.4f, %d cases, %d ties\n", r.CurrentFirstAt1, r.Decided, r.StaleInTop3, r.N, r.Ties)
	for _, c := range r.Cases {
		verdict := "stale-first"
		if c.CurrentFirst {
			verdict = "current-first"
		}
		switch {
		case c.ByDate:
			verdict += " (date)"
			if c.CurrentFirst && !c.Decided {
				verdict += " (narrow)"
			}
		case c.Tie:
			verdict += " (tie)"
		case c.CurrentFirst && !c.Decided:
			verdict += " (narrow)"
		}
		fmt.Fprintf(&s, "%-24s %-22s current %-6s (%.4f) best superseded %-6s (%.4f) stale-in-top-3 %v\n",
			c.ID, verdict, rankWord(c.CurrentRank), c.CurrentScore, rankWord(c.BestSupersededRank), c.SupersededScore, c.StaleInTop3)
	}
	return s.String()
}

//go:embed baseline.json
var baselineJSON []byte

// LoadBaseline is the recorded baseline (baseline.json).
func LoadBaseline() (Baseline, error) {
	var b Baseline
	if err := json.Unmarshal(baselineJSON, &b); err != nil {
		return b, fmt.Errorf("temporal set baseline: %w", err)
	}
	return b, nil
}
