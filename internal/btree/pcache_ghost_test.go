package btree

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPcacheGhostPage_ReleaseAfterRemovalWhilePinned is the invariant the whole
// apHash port hinges on: a page removed from the cache (via discard/truncate/
// stress-evict) while a caller still holds it pinned must NOT be re-added to the
// LRU when that caller finally releases it. apHash carries membership on the page
// via page.inCache (set by hashInsert, cleared by hashRemove); release() gates the
// LRU insert on inCache instead of re-probing a Go map.
//
// Concretely we assert, for each removal path, that after the late release:
//   - the page is not findable (hashRemove unlinked it),
//   - p.inCache is false and the page is NOT on the LRU (nRecyclable unchanged),
//   - nPage accounting is exact,
//   - the page's buffer was returned exactly once (no double-free / no leak),
//   - evictOne over the remaining real pages terminates and drains to zero (a
//     ghost on the LRU would make evictOne spin without shrinking nPage).
//
// SQLite never hits this case (its invariants forbid removing a pinned page from
// apHash), so pcache1Unpin adds to the LRU unconditionally; the inCache gate is
// the v2-specific guard. See quarrydb-tests:docs/quarrydb/btree/plans/2026-05-22-pcache-apHash-port.md.
func TestPcacheGhostPage_ReleaseAfterRemovalWhilePinned(t *testing.T) {
	t.Run("discard while pinned", func(t *testing.T) {
		pc := newPcache(4096, 100, true)

		// Pin two pages so we can verify accounting on the survivor too.
		keep := pc.create(1, 2)
		pc.release(keep) // page 1 is clean+unpinned → on LRU
		require.Equal(t, 1, pc.nRecyclable)

		pinned := pc.create(2, 2) // page 2 stays pinned
		require.Equal(t, 1, pinned.pinCount)
		require.True(t, pinned.inCache)
		require.Equal(t, 2, pc.nPage)

		// Force removal of the still-pinned page.
		pc.discard(2)
		assert.Nil(t, pc.hashFind(2), "discarded page must be unlinked from apHash")
		assert.False(t, pinned.inCache, "discard must clear inCache (ghost guard)")
		assert.Equal(t, 1, pc.nPage, "nPage must drop on discard")
		assert.Equal(t, 1, pc.nRecyclable, "discarding a pinned page must not touch the LRU")
		nRecBefore := pc.nRecyclable

		// Late release of the ghost: must be a no-op for the LRU and accounting.
		pc.release(pinned)
		assert.Equal(t, 0, pinned.pinCount)
		assert.False(t, pinned.inCache, "ghost must not be re-marked in-cache by release")
		assert.Nil(t, pc.hashFind(2), "ghost must not reappear in apHash after release")
		assert.Equal(t, nRecBefore, pc.nRecyclable, "ghost must NOT be added to the LRU on release")
		assert.Equal(t, 1, pc.nPage, "nPage must be unchanged by releasing a ghost")

		// evictOne must drain the one real page and then stop — no infinite loop.
		ev := pc.evictOne()
		require.NotNil(t, ev)
		assert.Equal(t, uint32(1), ev.pgno)
		assert.Equal(t, 0, pc.nPage)
		assert.Equal(t, 0, pc.nRecyclable)
		assert.Nil(t, pc.evictOne(), "evictOne on an empty LRU returns nil")
	})

	t.Run("truncate while pinned", func(t *testing.T) {
