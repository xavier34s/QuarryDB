package vindex

// vecCache is the vector cache behind lever 1. Within a write BATCH (one
// WriteTx, many Insert calls) the graph traversal, neighbour-selection heuristic
// and back-linking read many of the SAME node vectors — above all the entry
// point and the upper-layer hubs, which every insert touches. Vectors are
// immutable (a label's vector never changes for an Index's lifetime; compaction
// reuses labels only via a fresh Index), so a cached vector stays valid for the
// whole batch and each is read from the btree at most once.
//
// The cache is owned by a pooled searcher and reused across inserts/batches with
// a bounded, configurable RAM ceiling:
//
//   - capVecs caps the number of cached vectors. Once full, further misses fall
//     back to an uncached btree read — so RAM is at most capVecs*dim*4 bytes,
//     independent of graph size. Hubs are touched first and stay resident; only
//     the long tail misses.
//   - Vectors live in an ARENA of fixed-size blocks (append-only, never moved),
//     so a []float32 handed out earlier in the batch stays valid as the cache
//     grows. reset() rewinds the write cursor; blocks are kept and refilled.
//   - A flat open-addressing probe table (linear probing, power-of-two, pre-sized
//     for capVecs) maps label -> arena slot. reset() bumps a generation tag
//     instead of clearing, so a new batch resets occupancy in O(1).
//
// All fields are pointer-free value slices, so the cache adds no GC scan cost.
type vecCache struct {
	dim     int
	capVecs int
	block   int         // vectors per arena block
	blocks  [][]float32 // arena; each len == block*dim
	cur     int         // current block index
	off     int         // vectors filled in the current block

	label []uint32 // probe table: label stored at a position
	slot  []int32  // probe table: arena slot at a position
	seen  []uint32 // probe table: position occupied iff seen[i]==gen
	gen   uint32
	mask  uint32
	count int // cached vectors this generation
}

// Arena block size: a power of two so slotSlice resolves a slot with a shift +
// mask instead of integer division/modulo (it runs on every cache hit).
const (
	vecCacheBlockVecs  = 256 // vectors per arena block (1 << shift)
	vecCacheBlockShift = 8
	vecCacheBlockMask  = vecCacheBlockVecs - 1
)

// reset prepares the cache for a new batch. Allocation-free once dim and capVecs
// are stable (the arena blocks and probe table are reused): it just rewinds the
// arena cursor and bumps the generation tag.
func (c *vecCache) reset(dim, capVecs int) {
	if c.dim != dim || c.capVecs != capVecs || c.label == nil {
		c.dim = dim
		c.capVecs = capVecs
