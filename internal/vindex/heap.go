package vindex

// candidate is a (distance, label) pair used by the search frontier.
type candidate struct {
	dist  float32
	label uint32
}

// candLess orders candidates by (dist, label). The label tie-break makes the
// beam's ef-cut membership deterministic among exact-distance ties (the result
// set becomes the unique (dist,label)-smallest ef of the visited nodes) — a
// requirement of query verb coherence, where every verb must rank the same
// candidate set.
func candLess(a, b candidate) bool {
	return a.dist < b.dist || (a.dist == b.dist && a.label < b.label)
}

// cheap is a binary heap of candidates ordered by (dist, label); min-heap
// (closest at root) when max is false, max-heap (farthest at root) when true.
// Backing slice is reused across the search via the searcher.
type cheap struct {
	s   []candidate
	max bool
}

func (h *cheap) reset(max bool) {
	h.s = h.s[:0]
