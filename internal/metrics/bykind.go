package metrics

import (
	"strings"

	"github.com/Barben360/backsight/internal/feedback"
)

// used.by_kind and bank.churn's by_kind (decision 0096 §2): the kind of
// each memory, recorded with its shows and retirements, answers credit
// per show by kind and the kind of retired memories without a search.

// stepByKind is the quality step that fills used.by_kind.
const stepByKind = "bykind"

// kindCell is one kind of used.by_kind: its shows at all ranks and at
// ranks 1 to bySourceTopRank.
type kindCell struct {
	All  sourceStat `json:"all"`
	Top8 sourceStat `json:"top8"`
}

// kindsOf splits a kinds column (feedback.JoinKinds) into its kinds; a
// value the index kept as other, or none, is unknown, never a kind.
func kindsOf(col string) []string {
	if !feedback.ValidKinds(col) {
		return []string{unknownKey}
	}
	return strings.Split(col, "+")
}

// qualityByKind fills used.by_kind over the first shows of w, as
// used.by_source counts them: a memory's first prompt or search show of
// its session, credited when that session marks it used or confirmed at
// or after it. Its kinds are its show's, else those of the session's
// recall line nearest in time for the memory; a show counts under each
// of them, the headline once.
func qualityByKind(e env, w Window, obs map[string]Observation, met map[string]Metric) error {
	const id = "used.by_kind"
	since, until := w.Since.UnixMilli(), w.Until.UnixMilli()
	rows, err := e.tx.QueryContext(e.ctx, `
WITH f AS (
  SELECT s.session, s.turn, s.memory_id, s.rank, s.ts, s.kinds,
         ROW_NUMBER() OVER (PARTITION BY s.session, s.memory_id ORDER BY s.ts, s.source_file, s."offset", s.pos) AS rn
  FROM shows s
  WHERE s.path IN ('prompt', 'search') AND s.memory_id IS NOT NULL AND `+notPage("s.memory_id")+`
    AND s.session IN (SELECT w.session FROM shows w WHERE w.ts >= ? AND w.ts < ? AND w.path IN ('prompt', 'search')))
SELECT COALESCE(f.rank, 0),
       COALESCE(f.kinds, (SELECT r.kinds FROM recalls r WHERE r.session = f.session AND r.memory_id = f.memory_id AND r.kinds IS NOT NULL
                          ORDER BY abs(r.ts - f.ts), r.source_file, r."offset", r.pos LIMIT 1), ''),
       EXISTS (SELECT 1 FROM credits c WHERE c.session = f.session AND c.memory_id = f.memory_id
               AND c.verdict IN ('used', 'confirmed') AND c.ts >= f.ts)
FROM f
WHERE f.rn = 1 AND f.ts >= ? AND f.ts < ? AND `+sessionProject("f")+` AND `+sessionVersion("f"),
		since, until, since, until, e.q.Project, e.q.Project, e.q.version, e.q.version)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type cellAcc struct{ all, top creditAcc }
	byK := map[string]*cellAcc{}
	var all, top creditAcc
	for rows.Next() {
		var (
			rank     int64
			kinds    string
			credited bool
		)
		if err := rows.Scan(&rank, &kinds, &credited); err != nil {
			return err
		}
		inTop := rank >= 1 && rank <= bySourceTopRank
		all.add(credited)
		if inTop {
			top.add(credited)
		}
		for _, k := range kindsOf(kinds) {
			if byK[k] == nil {
				byK[k] = &cellAcc{}
			}
			byK[k].all.add(credited)
			if inTop {
				byK[k].top.add(credited)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	def, _ := DefOf(id)
	cells := make(map[string]kindCell, len(byK))
	for k, c := range byK {
		cells[k] = kindCell{All: c.all.stat(def), Top8: c.top.stat(def)}
	}
	obs[id] = Observation{Num: top.num, Den: top.den}
	met[id] = Metric{Num: i64(top.num), Den: i64(top.den), Value: ratio(top.num, top.den),
		Extra: map[string]any{"by_kind": cells, "all_ranks": all.stat(def), "top_rank": int64(bySourceTopRank)}}
	return nil
}

// retiredCell is one kind of bank.churn's by_kind: the retirements of
// memories of that kind, and the shows and credits (used or confirmed)
// those memories had up to their retirement.
type retiredCell struct {
	Retired  int64 `json:"retired"`
	Shown    int64 `json:"shown"`
	Credited int64 `json:"credited"`
}

// churnByKind is bank.churn's by_kind: the retire, hide and forget rows
// of w (a restore is none) in the project (churnInProject), each under
// every kind of its memory, with the shows and credits the memory had up
// to it, counted from the index (the ledger drops a forgotten memory's
// counts). The kinds are the retirement's own, else those of the
// memory's latest show or recall line carrying them up to it, else
// unknown.
func churnByKind(e env, w Window) (map[string]retiredCell, error) {
	rows, err := e.tx.QueryContext(e.ctx, `
SELECT COALESCE(r.kinds,
         (SELECT sh.kinds FROM shows sh WHERE sh.memory_id = r.memory_id AND sh.kinds IS NOT NULL AND sh.ts <= r.ts
            ORDER BY sh.ts DESC, sh.source_file DESC, sh."offset" DESC, sh.pos DESC LIMIT 1),
         (SELECT rc.kinds FROM recalls rc WHERE rc.memory_id = r.memory_id AND rc.kinds IS NOT NULL AND rc.ts <= r.ts
            ORDER BY rc.ts DESC, rc.source_file DESC, rc."offset" DESC, rc.pos DESC LIMIT 1), ''),
       (SELECT count(*) FROM shows sh WHERE sh.memory_id = r.memory_id AND sh.ts <= r.ts),
       (SELECT count(*) FROM credits c WHERE c.memory_id = r.memory_id AND c.verdict IN ('used', 'confirmed') AND c.ts <= r.ts)
FROM retirements r
WHERE r.ts >= ? AND r.ts < ? AND r.kind IN ('retire', 'hide', 'forget') AND r.memory_id IS NOT NULL AND `+churnInProject,
		w.Since.UnixMilli(), w.Until.UnixMilli(), e.q.Project, e.q.Project)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cells := map[string]retiredCell{}
	for rows.Next() {
		var kinds string
		var shown, credited int64
		if err := rows.Scan(&kinds, &shown, &credited); err != nil {
			return nil, err
		}
		for _, k := range kindsOf(kinds) {
			c := cells[k]
			c.Retired++
			c.Shown += shown
			c.Credited += credited
			cells[k] = c
		}
	}
	return cells, rows.Err()
}
