package stats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

// BriefingRow is one briefing_outcome event: what a session did with its
// briefing over the whole session (decision 0100 §3).
type BriefingRow struct {
	TS            time.Time `json:"-"`
	Session       string    `json:"session"`
	Source        string    `json:"source"`
	Arm           string    `json:"arm"`
	Page          bool      `json:"page"`
	PageCredited  bool      `json:"page_credited"`
	Items         int       `json:"items"`
	UsedIDs       []string  `json:"used_ids"`
	Turns         int       `json:"turns"`
	Used          int       `json:"used"`
	FirstSearched bool      `json:"first_searched"`
	InForce       string    `json:"in_force"`
}

// LoadBriefingOutcomes reads the briefing_outcome events in [from, to)
// from <state>/telemetry, each session once (the first), skipping lines
// that do not parse.
func LoadBriefingOutcomes(dir string, from, to time.Time) ([]BriefingRow, error) {
	var out []BriefingRow
	seen := map[string]bool{}
	for m := time.Date(from.UTC().Year(), from.UTC().Month(), 1, 0, 0, 0, 0, time.UTC); m.Before(to); m = m.AddDate(0, 1, 0) {
		f, err := os.Open(filepath.Join(dir, "events-"+m.Format("2006-01")+".jsonl"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rd := bufio.NewReader(f)
		for {
			raw, rerr := readLine(rd)
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				_ = f.Close()
				return nil, rerr
			}
			var l struct {
				TS    string `json:"ts"`
				Event string `json:"event"`
				BriefingRow
			}
			if raw != nil && bytes.Contains(raw, []byte(`"briefing_outcome"`)) && json.Unmarshal(raw, &l) == nil && l.Event == "briefing_outcome" {
				if ts, err := time.Parse(time.RFC3339Nano, l.TS); err == nil && !ts.Before(from) && ts.Before(to) && !seen[l.Session] {
					seen[l.Session] = true
					l.BriefingRow.TS = ts
					out = append(out, l.BriefingRow)
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
		}
		_ = f.Close()
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TS.Before(out[j].TS) })
	return out, nil
}

// The arms of BriefingReport: the A/B's two, and the sessions outside it.
const (
	ArmModel   = "model"
	ArmRecent  = "recent"
	ArmOutside = "outside"
)

// BriefingArm counts one arm's sessions. Compared: those whose briefing
// was not empty (both arms show nothing then); Used of them, the
// briefing used (the page credited or a listed memory used), UsedShare
// Used / Compared. Pages, PagesCredited; Items and ItemsUsed (the listed
// memories); Turns (typed) and MemoriesUsed, UsedPerTurn their ratio;
// FirstSearched: sessions whose first typed turn searched; InForce: the
// pages by what their In force kept.
type BriefingArm struct {
	Arm           string         `json:"arm"`
	Sessions      int            `json:"sessions"`
	Compared      int            `json:"compared"`
	Used          int            `json:"used"`
	UsedShare     float64        `json:"used_share"`
	Pages         int            `json:"pages"`
	PagesCredited int            `json:"pages_credited"`
	Items         int            `json:"items"`
	ItemsUsed     int            `json:"items_used"`
	Turns         int            `json:"turns"`
	MemoriesUsed  int            `json:"memories_used"`
	UsedPerTurn   float64        `json:"used_per_turn"`
	FirstSearched int            `json:"first_searched"`
	InForce       map[string]int `json:"in_force"`
}

// BriefingComparison is the rule fixed before the A/B's data (decision
// 0100 §6) at the counts so far: Difference, the model arm's used share
// less the recent arm's; Detectable, the smallest difference these
// counts can detect (two-sided 5 %, power 80 %); ModelAhead: Difference
// is above 0 and at least Detectable.
type BriefingComparison struct {
	Difference float64 `json:"difference"`
	Detectable float64 `json:"detectable"`
	ModelAhead bool    `json:"model_ahead"`
}

// BriefingReport is what `stats briefing` shows: the model and recent
// arms always, the sessions outside the A/B when there are any, and the
// comparison once both arms have a compared session.
type BriefingReport struct {
	From       time.Time           `json:"from"`
	To         time.Time           `json:"to"`
	Arms       []BriefingArm       `json:"arms"`
	Comparison *BriefingComparison `json:"comparison"`
}

// zDetect is z(0.975) + z(0.80): a two-sided test at 5 % with 80 % power.
const zDetect = 1.959964 + 0.841621

// Briefings counts rows by arm over [from, to).
func Briefings(rows []BriefingRow, from, to time.Time) BriefingReport {
	r := BriefingReport{From: from, To: to}
	arms := map[string]*BriefingArm{}
	for _, name := range []string{ArmModel, ArmRecent, ArmOutside} {
		arms[name] = &BriefingArm{Arm: name, InForce: map[string]int{}}
	}
	for _, row := range rows {
		a := arms[ArmOutside]
		if row.Arm == ArmModel || row.Arm == ArmRecent {
			a = arms[row.Arm]
		}
		a.Sessions++
		if row.Source != "empty" {
			a.Compared++
			if row.PageCredited || len(row.UsedIDs) > 0 {
				a.Used++
			}
		}
		if row.Page {
			a.Pages++
			if row.PageCredited {
				a.PagesCredited++
			}
		}
		if row.InForce != "" {
			a.InForce[row.InForce]++
		}
		a.Items += row.Items
		a.ItemsUsed += len(row.UsedIDs)
		a.Turns += row.Turns
		a.MemoriesUsed += row.Used
		if row.FirstSearched {
			a.FirstSearched++
		}
	}
	for _, name := range []string{ArmModel, ArmRecent, ArmOutside} {
		a := arms[name]
		if name == ArmOutside && a.Sessions == 0 {
			continue
		}
		a.UsedShare, a.UsedPerTurn = ratio(a.Used, a.Compared), ratio(a.MemoriesUsed, a.Turns)
		r.Arms = append(r.Arms, *a)
	}
	m, rc := arms[ArmModel], arms[ArmRecent]
	if m.Compared > 0 && rc.Compared > 0 {
		pooled := float64(m.Used+rc.Used) / float64(m.Compared+rc.Compared)
		c := BriefingComparison{Difference: m.UsedShare - rc.UsedShare,
			Detectable: zDetect * math.Sqrt(pooled*(1-pooled)*(1/float64(m.Compared)+1/float64(rc.Compared)))}
		c.ModelAhead = c.Difference > 0 && c.Difference >= c.Detectable
		r.Comparison = &c
	}
	return r
}

func ratio(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}

// InForceOrder is the order the In force counts are shown in.
var InForceOrder = []string{"kept", "cut", "dropped", "none"}

// InForceKeys are an arm's In force counts' keys: InForceOrder's first,
// then any other, sorted.
func InForceKeys(m map[string]int) []string {
	var keys []string
	for _, k := range InForceOrder {
		if m[k] > 0 {
			keys = append(keys, k)
		}
	}
	var rest []string
	for k := range m {
		if !slices.Contains(InForceOrder, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(keys, rest...)
}
