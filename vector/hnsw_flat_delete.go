package vector

// This file implements deletion, update and reclamation for FlatHNSW, plus a
// hard-delete-with-repair variant kept purely so the benchmarks can quantify
// why the tombstone strategy is the one worth landing.
//
// Why tombstones (soft delete) are the default
// --------------------------------------------
// The arena layout makes a true in-place delete expensive on two fronts:
//
//   - No reverse index. To physically unlink a node we must find every node
//     that points AT it. Nothing in the layout records incoming edges, so the
//     only way is to scan the whole adjacency arena: O(total_links). See
//     deleteHardRepairLocked, whose cost the benchmarks measure.
//
//   - Variable-length adjacency blocks. A node with top layer L owns a block of
//     M0 + L*M slots at an insertion-order offset. A freed id therefore cannot
//     be reused by a new node of a different level, so id reuse can't be a
//     simple free-list — it needs Compact to rewrite the arenas.
//
// A tombstone is O(1): flip a bit, drop the key from the lookup map. The node
// stays as a navigation waypoint (deleted nodes are still traversed by
// searchLayer, just never returned). The cost is deferred to query time
// (slightly more nodes traversed) and to a periodic Compact that rebuilds the
// arenas keeping only live nodes.

// Delete tombstones the vector for key. It returns false if the key is absent
// or already deleted. O(1); reclaim the space later with Compact.
func (h *FlatHNSW) Delete(key uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deleteLocked(key)
}

func (h *FlatHNSW) deleteLocked(key uint64) bool {
	id, ok := h.keyToID[key]
	if !ok || h.deleted[id] {
		return false
	}
	h.deleted[id] = true
	delete(h.keyToID, key)
	h.liveCount--
	if h.notifyDelete != nil {
		h.notifyDelete(id)
	}
	return true
}

// Update changes the vector stored for key. It is implemented as
// tombstone-old + insert-new: the old node keeps acting as a waypoint until
// Compact reclaims it, while the new node is linked into the graph at a fresh
// id using the new vector. This is the standard HNSW update because an in-place
// vector swap would leave both the node's own edges and every incoming edge
// computed against the stale vector (see UpdateInPlace for that variant and its
// caveats). Returns false if key does not exist.
func (h *FlatHNSW) Update(key uint64, vec []float32) bool {
	if len(vec) != h.dim {
		panic("vector: dimension mismatch")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.keyToID[key]; !ok {
		return false
	}
	h.deleteLocked(key)
	h.addLocked(key, vec)
	return true
}

// UpdateInPlace overwrites a node's vector without changing its id or re-running
// construction. It is cheap (no new node, no re-link of the whole graph) but
// lower quality: the node's outgoing edges and every incoming edge were chosen
// for the OLD vector and are not recomputed, so the node can end up poorly
// placed. Offered for benchmarking against Update; not recommended when the
// vector moves significantly. Returns false if key is absent or deleted.
func (h *FlatHNSW) UpdateInPlace(key uint64, vec []float32) bool {
	if len(vec) != h.dim {
		panic("vector: dimension mismatch")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
