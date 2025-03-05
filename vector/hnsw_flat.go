package vector

import (
	"math/rand"
	"sync"
)

// FlatHNSW is a struct-of-arrays / arena implementation of HNSW. Compared to
// the map-based HNSW it differs in three memory-conscious ways:
//
//  1. Vectors live in one contiguous []float32 slab (vectors), indexed by a
//     dense uint32 id. No per-vector slice header, no N pointers for the GC to
//     scan, sequential reads for the SIMD distance kernels.
//
//  2. Adjacency lists live in one flat []uint32 arena (links) plus a flat
//     []int32 count arena. Each node's links are appended once at insert time
//     (ids are dense and monotonic, so the arena grows append-only — exactly
//     the access pattern an arena is good at). No map[K]*node per node.
//
//  3. The per-query visited set and the two search heaps are pooled and reused
//     (see flatScratch / visitedList), so a steady-state search allocates
//     nothing.
//
// The same arena layout is what BtreeHNSW serialises to / from disk.
type FlatHNSW struct {
	M              int     // max neighbours per node on layers >= 1
	M0             int     // max neighbours per node on layer 0 (commonly 2*M)
	Ml             float64 // level generation factor
	EfSearch       int     // candidate-list size at query time
	EfConstruction int     // candidate-list size at insert time

	dim  int
	dist DistanceFunc
	rng  *rand.Rand

	mu      sync.RWMutex
	vectors []float32 // arena: vector for id at [id*dim : (id+1)*dim]
	keys    []uint64  // id -> caller key
	keyToID map[uint64]uint32
	level   []int32 // id -> top layer of the node

	// deleted[id] tombstones a node: it stays in the arenas and is still
	// traversed during graph navigation (it may be a vital waypoint), but is
	// excluded from search results and from neighbour selection. liveCount is
	// the number of non-deleted nodes. Tombstones are reclaimed by Compact.
	deleted   []bool
	liveCount int

	// Adjacency arena. For a node with top layer L the block holds M0 slots for
	// layer 0 followed by L blocks of M slots for layers 1..L. counts holds L+1
	// entries (one neighbour-count per layer).
	links    []uint32
	counts   []int32
	linkOff  []int32 // id -> start of node's block in links
	countOff []int32 // id -> start of node's block in counts

	entryID  uint32
	topLayer int32
	hasEntry bool

	// notifyDirty, when set, is called with the id of every node whose data or
	// adjacency changed. BtreeHNSW uses it to track which records to persist.
	notifyDirty func(id uint32)
	// notifyDelete, when set, is called with the id of every tombstoned node so
	// the persistence layer can record a (cheap) tombstone instead of rewriting
	// the whole node record.
	notifyDelete func(id uint32)

	scratch sync.Pool
}

// NewFlatHNSW creates an empty arena-backed HNSW. seed makes level generation
// deterministic; pass 0 for a fixed default.
func NewFlatHNSW(dim int, m Metric, seed int64) *FlatHNSW {
	M := 16
	return &FlatHNSW{
		M:              M,
		M0:             2 * M,
		Ml:             0.25,
		EfSearch:       20,
		EfConstruction: 200,
		dim:            dim,
		dist:           m.DistanceFor(),
		rng:            rand.New(rand.NewSource(seed)),
		keyToID:        make(map[uint64]uint32),
	}
}

// Len returns the number of live (non-deleted) vectors.
func (h *FlatHNSW) Len() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.liveCount
}

// PhysicalLen returns the number of slots in the arenas, including tombstones.
// PhysicalLen-Len is the reclaimable space waiting for Compact.
func (h *FlatHNSW) PhysicalLen() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.keys)
}

func (h *FlatHNSW) vectorAt(id uint32) []float32 {
	return h.vectors[int(id)*h.dim : (int(id)+1)*h.dim]
}

func (h *FlatHNSW) randomLevel() int32 {
	var l int32
	for h.rng.Float64() < h.Ml {
		l++
		if l > 30 { // hard cap, matches typical HNSW guards
			break
		}
	}
	return l
}

// neighborSlots returns the [start, cap) of a node's link region for a layer.
func (h *FlatHNSW) neighborSlots(id uint32, layer int32) (start, capacity int) {
	base := int(h.linkOff[id])
	if layer == 0 {
		return base, h.M0
	}
	return base + h.M0 + int(layer-1)*h.M, h.M
}

func (h *FlatHNSW) neighbors(id uint32, layer int32) []uint32 {
	start, _ := h.neighborSlots(id, layer)
	cnt := int(h.counts[int(h.countOff[id])+int(layer)])
	return h.links[start : start+cnt]
}

// addNeighbor links newID into id's neighbour set on layer, pruning to the
// farthest-out if the set is full (the same "drop worst" rule coder/hnsw uses).
func (h *FlatHNSW) addNeighbor(id, newID uint32, layer int32) {
	start, capacity := h.neighborSlots(id, layer)
	cntIdx := int(h.countOff[id]) + int(layer)
	cnt := int(h.counts[cntIdx])

	// already linked?
	for i := 0; i < cnt; i++ {
		if h.links[start+i] == newID {
			return
		}
	}
	if cnt < capacity {
		h.links[start+cnt] = newID
		h.counts[cntIdx] = int32(cnt + 1)
		return
	}
	// full: replace the farthest existing neighbour if newID is closer.
	base := h.vectorAt(id)
	newDist := h.dist(base, h.vectorAt(newID))
	worstIdx, worstDist := -1, newDist
	for i := 0; i < cnt; i++ {
		d := h.dist(base, h.vectorAt(h.links[start+i]))
		if d > worstDist {
			worstDist, worstIdx = d, i
