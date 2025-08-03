package vector

// candidate is a (distance, internal-id) pair used by the flat HNSW search
// frontier. Kept tiny (8 bytes) so the heaps stay cache-friendly.
type candidate struct {
	dist float32
	id   uint32
}

// cheap is a binary heap of candidates. When max is true it is a max-heap
// (root = farthest), otherwise a min-heap (root = closest). The flat HNSW
// search keeps a min-heap of nodes still to expand and a max-heap of the best
// results found so far — the classic two-heap HNSW layer search.
//
// The backing slice is reused across searches via heapPool to keep the hot
// search path allocation-free.
type cheap struct {
	s   []candidate
	max bool
}

func (h *cheap) reset(max bool) {
	h.s = h.s[:0]
	h.max = max
}

func (h *cheap) len() int { return len(h.s) }

func (h *cheap) less(i, j int) bool {
	if h.max {
		return h.s[i].dist > h.s[j].dist
	}
	return h.s[i].dist < h.s[j].dist
}

func (h *cheap) push(c candidate) {
	h.s = append(h.s, c)
	i := len(h.s) - 1
	for i > 0 {
		parent := (i - 1) / 2
		if !h.less(i, parent) {
			break
		}
		h.s[i], h.s[parent] = h.s[parent], h.s[i]
		i = parent
	}
}

func (h *cheap) peek() candidate { return h.s[0] }

func (h *cheap) pop() candidate {
	n := len(h.s) - 1
	top := h.s[0]
	h.s[0] = h.s[n]
	h.s = h.s[:n]
