package cli

import (
	"slices"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/instructions"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/telemetry"
)

// journalRecall records what a memory_search returned, as a recall audit
// event: each hit's id, rank, rank without the boost, server's score,
// score without the boost and boost, its sources and kinds, and whether the boost changed which
// hits were returned (set_changed: one ranked past them without it, or
// only the boost let it in) or their order. Only for the session this
// server belongs to (a current record), unpaused, under its current
// turn, when feedback is on; ids and numbers only. A failure is logged,
// never fails the search.
func (d mcpDeps) journalRecall(live session.Live, found string, res recall.Result) {
	// Not under a session found by its id: after a /clear it is the
	// previous session, whose audit this search is not part of. Under a
	// harness naming each call's session (Codex), the record of that
	// session, the call's own (0085 D4).
	if !d.cfg.Feedback.Enabled || !hookRecorded(found) || len(res.Hits) == 0 {
		return
	}
	if paused, _ := session.Paused(d.dirs.SessionsDir(), live.SessionID); paused {
		return
	}
	e := feedback.Event{Kind: feedback.KindRecall, Path: "search", Items: make([]feedback.Item, 0, len(res.Hits))}
	setChanged, orderChanged := false, false
	for i, h := range res.Hits {
		e.Items = append(e.Items, feedback.Item{ID: h.ID, Rank: i + 1, RankWithoutBoost: h.RankWithoutBoost, Reranker: h.Reranker, Boost: h.Boost,
			ScoreWithoutBoost: scoreWithoutBoost(h), Source: feedback.JoinSources(h.Sources), Kinds: feedback.JoinKinds(h.ShownKinds)})
		switch {
		case h.RankWithoutBoost != 0:
			setChanged = setChanged || h.RankWithoutBoost > res.CutWithoutBoost
			orderChanged = orderChanged || h.RankWithoutBoost != i+1
		case h.Boost != 0: // only the boost let it in
			setChanged = true
		}
	}
	if setChanged {
		e.Flags = append(e.Flags, feedback.FlagSetChanged)
	}
	if orderChanged {
		e.Flags = append(e.Flags, feedback.FlagOrderChanged)
	}
	dir := d.dirs.FeedbackDir()
	if t, ok := feedback.CurrentTurn(dir, live.SessionID); ok {
		e.Turn = t.ID
	}
	j := feedback.NewJournal(dir, feedback.Common{Session: live.SessionID, Project: live.Project, Binary: buildinfo.Version, V: instructions.Version, Client: d.harnessOf().ID()})
	if err := j.Append(e); err != nil {
		d.tw.Emit(telemetry.FeedbackError(telemetry.FeedbackReasonJournalWrite))
	}
}

// firstSearchOfTurn: no memory_search has returned hits yet in the
// current turn of the call's session, read in its journal before this
// search joins it (journalRecall): its answer then carries the follow-up
// line (decision 0103). False when nothing could tell the next search from
// this one: feedback off, no hook record, a paused session, no turn known
// or a journal that cannot be read. A subagent's searches count in the
// session's turn.
func (d mcpDeps) firstSearchOfTurn(live session.Live, found string, journal func() ([]feedback.Event, error)) bool {
	if d.readOnly || !d.cfg.Feedback.Enabled || !hookRecorded(found) {
		return false
	}
	if paused, _ := session.Paused(d.dirs.SessionsDir(), live.SessionID); paused {
		return false
	}
	turn, ok := feedback.CurrentTurn(d.dirs.FeedbackDir(), live.SessionID)
	if !ok || turn.ID == "" {
		return false
	}
	events, err := journal()
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(events, func(e feedback.Event) bool {
		return e.Kind == feedback.KindRecall && e.Path == "search" && e.Session == live.SessionID && e.Turn == turn.ID
	})
}
