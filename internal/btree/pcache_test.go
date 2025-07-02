package btree

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPcacheCreateFetch(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	require.NotNil(t, pg)
	assert.Equal(t, uint32(1), pg.pgno)
	assert.Equal(t, 1, pg.pinCount)
	assert.Len(t, pg.data, 4096)

	// Fetch the same page should return same object and increment pinCount
	pg2 := pc.fetch(1)
	require.NotNil(t, pg2)
	assert.Equal(t, uint32(1), pg2.pgno)
	assert.Equal(t, 2, pg.pinCount) // create(1) + fetch(1)

	// Fetch non-existent page
	pg3 := pc.fetch(999)
	assert.Nil(t, pg3)
}

func TestPcacheCreateExisting(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg1 := pc.create(5, 2)
	pg1.data[0] = 42
	pc.release(pg1)

	// Create the same page again should return existing
	pg2 := pc.create(5, 2)
	assert.Equal(t, uint8(42), pg2.data[0])
	pc.release(pg2)
}

func TestPcacheRelease(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	assert.Equal(t, 1, pg.pinCount)
	pc.release(pg)
	assert.Equal(t, 0, pg.pinCount)

	// After release, page should be in LRU (clean)
	assert.Equal(t, 1, pc.nRecyclable)
}

func TestPcacheDirtyPages(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg1 := pc.create(1, 2)
	pg2 := pc.create(2, 2)
	pg3 := pc.create(3, 2)

	// No dirty pages initially
	assert.Empty(t, pc.dirtyPages())

	pc.makeDirty(pg1)
	pc.makeDirty(pg3)

	dirty := pc.dirtyPages()
	assert.Len(t, dirty, 2)
	assert.Equal(t, 2, pc.nDirty)

	// Making already-dirty page dirty again should be no-op
	pc.makeDirty(pg1)
	assert.Len(t, pc.dirtyPages(), 2)

	// Clean a page
	pc.makeClean(pg1)
	dirty = pc.dirtyPages()
	assert.Len(t, dirty, 1)
	assert.Equal(t, uint32(3), dirty[0].pgno)

	pc.release(pg1)
	pc.release(pg2)
	pc.release(pg3)
}

func TestPcacheMakeCleanPinned(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	assert.True(t, pg.dirty)
	assert.Equal(t, 1, pc.nDirty)

	// makeClean while pinned: should remove from dirty list but NOT add to LRU
	pc.makeClean(pg)
	assert.False(t, pg.dirty)
	assert.Equal(t, 0, pc.nDirty)

	// Now release -> should go to LRU
	pc.release(pg)
	assert.Equal(t, pg.pinCount, 0)
}

// TestPcacheMakeCleanUnpinnedNonPurgeable asserts that cleaning an unpinned
// page in a non-purgeable (InMemory) cache leaves it OFF the LRU/recyclable
// set. Mirrors SQLite sqlite3PcacheMakeClean (pcache.c:622-624), whose
// trailing pcacheUnpin (pcache.c:265-271) is a no-op for non-purgeable caches.
func TestPcacheMakeCleanUnpinnedNonPurgeable(t *testing.T) {
	pc := newPcache(4096, 100, false) // non-purgeable (InMemory)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	pc.release(pg) // unpinned; dirty pages stay off LRU
	assert.Equal(t, 0, pg.pinCount)
	assert.True(t, pg.dirty)
	assert.Equal(t, 1, pc.nDirty)
	assert.Equal(t, 0, pc.nRecyclable)
	assert.Nil(t, pc.lruHead)

	// makeClean of the unpinned page in a non-purgeable cache must NOT add it
	// to the LRU (matching C's pcacheUnpin no-op).
	pc.makeClean(pg)
	assert.False(t, pg.dirty)
	assert.Equal(t, 0, pc.nDirty)
	assert.Equal(t, 0, pc.nRecyclable)
	assert.Nil(t, pc.lruHead)
}

// TestPcacheMakeCleanUnpinnedPurgeable is the companion case: a purgeable
// cache DOES place a cleaned unpinned page onto the LRU/recyclable set.
func TestPcacheMakeCleanUnpinnedPurgeable(t *testing.T) {
	pc := newPcache(4096, 100, true) // purgeable

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	pc.release(pg) // unpinned; dirty pages stay off LRU until cleaned
	assert.Equal(t, 0, pg.pinCount)
	assert.Equal(t, 0, pc.nRecyclable)

	pc.makeClean(pg)
	assert.False(t, pg.dirty)
	assert.Equal(t, 1, pc.nRecyclable)
	assert.Equal(t, pg, pc.lruHead)
}

func TestPcacheLRUEviction(t *testing.T) {
	pc := newPcache(4096, 3, true) // max 3 pages

	// Create and release 3 clean pages
	for i := uint32(1); i <= 3; i++ {
		pg := pc.create(i, 2)
		pc.release(pg)
	}
	assert.Equal(t, 3, pc.nPage)
	assert.Equal(t, 3, pc.nRecyclable)

	// Creating a 4th page should evict the oldest clean page (page 1)
	pg4 := pc.create(4, 2)
	assert.NotNil(t, pg4)
	assert.Nil(t, pc.hashFind(1)) // page 1 should be evicted
	assert.NotNil(t, pc.hashFind(2))
	assert.NotNil(t, pc.hashFind(3))
	assert.NotNil(t, pc.hashFind(4))
	pc.release(pg4)
}

func TestPcacheDirtyPagesNotEvicted(t *testing.T) {
	pc := newPcache(4096, 2, true) // max 2 pages

	pg1 := pc.create(1, 2)
	pc.makeDirty(pg1)
	pc.release(pg1)

	pg2 := pc.create(2, 2)
	pc.makeDirty(pg2)
	pc.release(pg2)

	// Both are dirty, cache is "full" but dirty pages won't be evicted
	pg3 := pc.create(3, 2)
	assert.NotNil(t, pg3)
	// All 3 should still be present (dirty pages can't be evicted)
	assert.NotNil(t, pc.hashFind(1))
	assert.NotNil(t, pc.hashFind(2))
	pc.release(pg3)
}

func TestPcacheDiscard(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.release(pg)

	pc.discard(1)
	assert.Nil(t, pc.hashFind(1))
	assert.Nil(t, pc.fetch(1))

	// Discard non-existent page should not panic
	pc.discard(999)
}

func TestPcacheDiscardDirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	pc.release(pg)

	assert.Equal(t, 1, pc.nDirty)
	pc.discard(1)
	assert.Equal(t, 0, pc.nDirty)
	assert.Nil(t, pc.hashFind(1))
}

func TestPcacheClear(t *testing.T) {
	pc := newPcache(4096, 100, true)

	for i := uint32(1); i <= 10; i++ {
		pg := pc.create(i, 2)
		if i%2 == 0 {
			pc.makeDirty(pg)
		}
		pc.release(pg)
	}

	pc.clear()
	assert.Zero(t, pc.nPage)
	assert.Equal(t, 0, pc.nRecyclable)
	assert.Equal(t, 0, pc.nDirty)
	assert.Nil(t, pc.lruHead)
	assert.Nil(t, pc.lruTail)
	assert.Nil(t, pc.dirtyHead)
}

func TestPcacheTruncate(t *testing.T) {
	pc := newPcache(4096, 100, true)

	for i := uint32(1); i <= 10; i++ {
		pg := pc.create(i, 2)
		pc.release(pg)
	}

	pc.truncate(5)
	assert.Equal(t, 5, pc.nPage)
	for i := uint32(1); i <= 5; i++ {
		assert.NotNil(t, pc.hashFind(i))
	}
	for i := uint32(6); i <= 10; i++ {
		assert.Nil(t, pc.hashFind(i))
	}
}

// TestPcacheTruncateMaxKeyWindow covers truncate's maxKey paths: a limit at
// or above the largest page is a no-op, a limit a few pages below it walks
// only the slots those pages hash to (also across the slot wrap), a far
// lower one the whole table — each leaving exactly the pages at or below
// the limit.
func TestPcacheTruncateMaxKeyWindow(t *testing.T) {
	pc := newPcache(4096, 1000, true)
	nHash := uint32(len(pc.apHash))
	require.GreaterOrEqual(t, nHash, uint32(minHashSize))
	add := func(pgnos ...uint32) {
		for _, i := range pgnos {
			pc.release(pc.create(i, 2))
		}
	}
	has := func(pgnos ...uint32) {
		t.Helper()
		for _, i := range pgnos {
			assert.NotNil(t, pc.hashFind(i), "page %d", i)
		}
	}
	lacks := func(pgnos ...uint32) {
		t.Helper()
		for _, i := range pgnos {
			assert.Nil(t, pc.hashFind(i), "page %d", i)
		}
	}
	// Pages 1..100 plus a run straddling the slot wrap, nHash-4 .. nHash+6.
	for i := uint32(1); i <= 100; i++ {
		add(i)
	}
	for i := nHash - 4; i <= nHash+6; i++ {
		add(i)
	}
	require.Equal(t, nHash+6, pc.maxKey)
	n := pc.nPage

	pc.truncate(nHash + 6) // no page above: a no-op
	assert.Equal(t, n, pc.nPage)
	assert.Equal(t, nHash+6, pc.maxKey)

	pc.truncate(nHash - 1) // the window wraps the table end
	assert.Equal(t, nHash-1, pc.maxKey)
	has(nHash-4, nHash-3, nHash-2, nHash-1)
	lacks(nHash, nHash+1, nHash+6)
	assert.Equal(t, n-7, pc.nPage)

	pc.truncate(60) // a window within the table
	assert.Equal(t, uint32(60), pc.maxKey)
	has(1, 60)
	lacks(61, 100, nHash-4)
	assert.Equal(t, 60, pc.nPage)

	add(2 * nHash) // a far page: the general case walks the whole table
	pc.truncate(1)
	assert.Equal(t, uint32(1), pc.maxKey)
	has(1)
	lacks(2, 60, 2*nHash)
	assert.Equal(t, 1, pc.nPage)

	// nHash+1 pages above the limit: the first and last of them share a slot,
	// so a window would cover only that slot; the whole table is walked.
	pc = newPcache(4096, 1000, true)
	const base = uint32(10)
	add(base, base+1, base+2, base+nHash+1)
	pc.truncate(base)
	has(base)
	lacks(base+1, base+2, base+nHash+1)
	assert.Equal(t, 1, pc.nPage)
}

func TestPcacheTruncateDirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	for i := uint32(1); i <= 5; i++ {
		pg := pc.create(i, 2)
		pc.makeDirty(pg)
		pc.release(pg)
	}

	pc.truncate(2)
	assert.Equal(t, 2, pc.nDirty)
	assert.NotNil(t, pc.hashFind(1))
	assert.NotNil(t, pc.hashFind(2))
	assert.Nil(t, pc.hashFind(3))
}

func TestPcacheFetchMovesFromLRU(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.release(pg)
	assert.Equal(t, 1, pc.nRecyclable)

	// Fetching should remove from LRU
	pg2 := pc.fetch(1)
	assert.NotNil(t, pg2)
	assert.Equal(t, 0, pc.nRecyclable)

	pc.release(pg2)
	assert.Equal(t, 1, pc.nRecyclable)
}
