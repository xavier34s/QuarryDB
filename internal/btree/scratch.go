package btree

// scratchPool is a small bounded free-list of reusable []T scratch slices,
// generalizing the cell-buffer scratch pattern (SQLite Pager.pTmpSpace /
// sqlite3ScratchMalloc, pager.c). A free-list rather than a single slot because
// the balance path needs several alive AT ONCE: balanceNonroot's pooled cells
// coexist with the collect* buffers of up to NB gathered siblings, and a
// cascade up the tree (insertSepIntoAncestor → balanceNonroot on the parent)
// nests another full set before the child's set is recycled.
//
// RAM stays controllable: at most cellScratchMax entries are retained per pool,
// each converging on the working-set size of one balance (see put's
// keep-the-larger policy) — no sync.Pool, no unbounded growth. Writes are
// single-threaded, so no locking.
type scratchPool[T any] struct {
	free [][]T
	// clearOnPut zeroes the full capacity of a returned slice before pooling
	// it, releasing references (pointers, sub-slices) held by stale entries so
	// they do not pin their backing arrays in the GC. Enable for element types
	// that contain pointers; leave off for plain scalar buffers.
	clearOnPut bool
}

// take removes and returns a reusable slice (length 0) whose capacity is
// >= minCap. Returns nil if none qualifies — the caller then allocates its
// own, which put folds back into the pool, so the pool self-tunes to the
// workload's sizes. The caller owns the returned slice until it puts it back.
func (sp *scratchPool[T]) take(minCap int) []T {
	for i := len(sp.free) - 1; i >= 0; i-- {
		if cap(sp.free[i]) >= minCap {
			s := sp.free[i][:0]
			last := len(sp.free) - 1
