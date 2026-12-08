package recall

// collapseSameFact gives one place to the hits drawn from the same source
// fact (issue 395): one fact often yields several observations, one per
// facet. hits come best first; a hit that shares a source fact with a
// better hit kept is dropped, its id added to that hit's SameFact, so the
// places it held go to the next distinct hits. Only the facts of the hits
// kept count: a hit sharing a fact with a collapsed hit alone keeps a
// place of its own. A hit without facts (a raw fact, or a search that
// read none) never collapses. With no fact shared, hits come back as
// they were. Scores and order are left as they are: only places change.
func collapseSameFact(hits []Hit) []Hit {
	if len(hits) == 0 {
		return hits
	}
	kept := make([]Hit, 0, len(hits))
	owner := map[string]int{} // a kept hit's fact → its place in kept
	for _, h := range hits {
		at := -1
		for _, f := range h.Facts {
			if i, ok := owner[f]; ok && (at < 0 || i < at) {
				at = i
			}
		}
		if at >= 0 {
			kept[at].SameFact = append(kept[at].SameFact, h.ID)
			continue
		}
		for _, f := range h.Facts {
			owner[f] = len(kept)
		}
		kept = append(kept, h)
	}
	return kept
}
