package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// GROUP A: Cursor.Previous() backward traversal through multi-level B-trees
// Targets: L2929-2993 in btree.go
// =============================================================================

// TestDeep_PrevFullTraversalMultiLevel creates a B-tree with enough entries to
// produce 3+ levels and iterates backward through all entries using Previous().
// This exercises the interior frame descent paths during backward traversal.
func TestDeep_PrevFullTraversalMultiLevel(t *testing.T) {
	// Use a small page size to create more levels with fewer keys.
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert enough entries to get 3+ levels with 512-byte pages.
	// With 512-byte pages, each leaf holds ~15-20 small entries,
	// each interior holds ~30 children. So 1000+ entries => 3 levels.
	n := 2000
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns, k, v))
	}
	require.NoError(t, tx2.Commit())

	// Read traversal: Last then Previous through all entries.
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, err := db.getNamespaceLocked("data")
	require.NoError(t, err)
	cur := rtx.NewCursor(ns2)

	require.NoError(t, cur.Last())
	require.True(t, cur.Valid())

	// Collect all keys in reverse order
	var count int
	var lastKey []byte
	for cur.Valid() {
		k, kerr := cur.Key()
		require.NoError(t, kerr)
		if lastKey != nil {
			// Ensure descending order
			assert.True(t, bytes.Compare(k, lastKey) < 0,
				"expected %s < %s", string(k), string(lastKey))
		}
		lastKey = bytes.Clone(k)
		count++
		require.NoError(t, cur.Previous())
	}
	assert.Equal(t, n, count, "should traverse all entries in reverse")
}

// TestDeep_PrevFromMiddleMultiLevel positions a cursor in the middle of a
// multi-level tree and walks backward, covering the descent-to-rightmost-leaf
// path in Previous().
func TestDeep_PrevFromMiddleMultiLevel(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	n := 1000
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns, k, v))
	}
	require.NoError(t, tx2.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, err := db.getNamespaceLocked("data")
	require.NoError(t, err)
	cur := rtx.NewCursor(ns2)

	// Seek to the middle
	midKey := fmt.Appendf(nil, "key-%06d", n/2)
	require.NoError(t, cur.Seek(midKey))
	require.True(t, cur.Valid())

	// Walk backward for half the entries
	prevCount := 0
	for cur.Valid() {
		_, kerr := cur.Key()
		require.NoError(t, kerr)
		prevCount++
		require.NoError(t, cur.Previous())
	}
	// Should have traversed roughly n/2 + 1 entries
	assert.True(t, prevCount >= n/2, "prevCount=%d, expected >= %d", prevCount, n/2)
}

// TestDeep_PrevAndNextSymmetry verifies that Previous and Next are symmetric:
// walking forward then backward should yield the same entries.
func TestDeep_PrevAndNextSymmetry(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	n := 500
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns, k, v))
	}
	require.NoError(t, tx2.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, err := db.getNamespaceLocked("data")
	require.NoError(t, err)

	// Collect forward
	cur1 := rtx.NewCursor(ns2)
	var forwardKeys []string
	require.NoError(t, cur1.First())
	for cur1.Valid() {
		k, kerr := cur1.Key()
		require.NoError(t, kerr)
		forwardKeys = append(forwardKeys, string(k))
		require.NoError(t, cur1.Next())
	}

	// Collect backward
	cur2 := rtx.NewCursor(ns2)
	var backwardKeys []string
	require.NoError(t, cur2.Last())
	for cur2.Valid() {
		k, kerr := cur2.Key()
		require.NoError(t, kerr)
		backwardKeys = append(backwardKeys, string(k))
		require.NoError(t, cur2.Previous())
	}

	require.Equal(t, len(forwardKeys), len(backwardKeys))
	for i := range forwardKeys {
		assert.Equal(t, forwardKeys[i], backwardKeys[len(backwardKeys)-1-i])
	}
}

// =============================================================================
// GROUP B: Delete through multi-level tree + fragmentation rebuild
// Targets: L2026-2115 in btree.go
// =============================================================================

// TestDeep_DeleteMultiLevelTreeTraversal exercises the interior page traversal
// in Delete() by deleting entries from a multi-level tree.
func TestDeep_DeleteMultiLevelTreeTraversal(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	n := 500
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns, k, v))
	}
	require.NoError(t, tx2.Commit())

	// Delete entries from the middle in small batches to exercise interior
	// page traversal without overwhelming the tree.
	deleted := 0
	for batch := 0; batch < 5; batch++ {
		tx3, err := db.BeginWrite()
		require.NoError(t, err)
		ns3, err := db.getNamespaceLocked("data")
		require.NoError(t, err)
		start := 100 + batch*40
		for i := start; i < start+40 && i < 300; i++ {
			k := fmt.Appendf(nil, "key-%06d", i)
			err := tx3.Delete(ns3, k)
			if err == nil {
				deleted++
			}
		}
		require.NoError(t, tx3.Commit())
	}

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, n-deleted, countKeys(t, db, "data"))
}

// TestDeep_DeleteFragmentationRebuildPath triggers fragmentation-based rebuild
// in Delete (L2094-2108: needsRebuild when fragBytes > 60).
// Strategy: use small page size, insert many small-value entries, then delete
// them one by one in a pattern that accumulates fragmentation.
func TestDeep_DeleteFragmentationRebuildPath(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert entries with medium-sized values so each cell uses ~20+ bytes.
	// With 512-byte pages, a leaf holds ~15-20 cells.
	// Deleting ~4-5 cells from the middle (not from content boundary) will
	// accumulate fragBytes > 60, triggering rebuild.
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 20; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := bytes.Repeat([]byte{byte(i)}, 15)
		require.NoError(t, tx2.Put(ns2, key, val))
	}
	require.NoError(t, tx2.Commit())

	// Delete entries from the middle (not the last-inserted, to avoid content
	// boundary reclaim) to accumulate fragmentation.
	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	// Delete keys 5..10 one by one. Each deletion adds ~20 bytes of frag.
	// After 3-4 deletions, fragBytes should exceed 60.
	for i := 5; i <= 10; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx3.Delete(ns3, key))
	}
	require.NoError(t, tx3.Commit())

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 14, countKeys(t, db, "t1"))
}

// TestDeep_DeleteAllFromMultiLevelTree deletes all entries from a multi-level
// tree to exercise the empty-page freeing and parent removal paths.
func TestDeep_DeleteAllFromMultiLevelTree(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	n := 200
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns, k, v))
	}
	require.NoError(t, tx2.Commit())

	// Delete all entries in batches of 50 per transaction
	for batch := 0; batch*50 < n; batch++ {
		tx3, err := db.BeginWrite()
		require.NoError(t, err)
		ns3, err := db.getNamespaceLocked("data")
		require.NoError(t, err)
		start := batch * 50
		end := start + 50
		if end > n {
			end = n
		}
		for i := start; i < end; i++ {
			k := fmt.Appendf(nil, "key-%06d", i)
			require.NoError(t, tx3.Delete(ns3, k))
		}
		require.NoError(t, tx3.Commit())
	}

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 0, countKeys(t, db, "data"))
}

// TestDeep_DeleteOverflowCellMultiLevel deletes a cell with overflow data from
// a multi-level tree to exercise the overflow chain freeing path (L2111-2115).
func TestDeep_DeleteOverflowCellMultiLevel(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert many small entries to build a multi-level tree
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 0; i < 200; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)
		require.NoError(t, tx2.Put(ns2, k, v))
	}
	// Insert an overflow entry (key+value > maxLocal for 512-byte pages)
	// maxLocal for 512 = ((512-12)*64/255)-23 = (32000/255)-23 = 125-23 = 102
	bigKey := []byte("key-overflow-big")
	bigVal := bytes.Repeat([]byte("X"), 200)
	require.NoError(t, tx2.Put(ns2, bigKey, bigVal))
	require.NoError(t, tx2.Commit())

	// Delete the overflow entry
	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx3.Delete(ns3, bigKey))
	require.NoError(t, tx3.Commit())

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 200, countKeys(t, db, "t1"))
}

// =============================================================================
// GROUP C: insertIntoParent traversal (L1905-1945)
// Targets the OLD code path via insertIntoPage/insertIntoLeaf/splitLeafAndInsert
// =============================================================================

// TestDeep_InsertIntoParentViaInsertIntoPage exercises the insertIntoParent
// path by using insertIntoPage directly, which triggers the old non-path-tracked
// code path. When splits occur at non-root levels, insertIntoParent traverses
// from the root to find the parent.
func TestDeep_InsertIntoParentViaInsertIntoPage(t *testing.T) {
	p := tempPager(t)

	rootPg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: rootPg.pgno, writable: true}

	// Initialize as a leaf page
	rootPg.header.pageType = pageTypeLeafIdx
	rootPg.header.cellContentOff = uint16(p.usableSize())
	hdr := 0
	if rootPg.pgno == 1 {
		hdr = dbHeaderSize
	}
	rootPg.header.serialize(rootPg.data[hdr:])
	p.releasePage(rootPg)

	// Insert enough entries to trigger multiple levels of splits.
	// With 4096-byte pages, we need ~200+ entries to get past a single root split.
	// After the first root split, subsequent splits at non-root leaves will
	// invoke insertIntoParent which traverses from root.
	for i := 0; i < 500; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v := fmt.Appendf(nil, "val-%06d", i)

		pg, gerr := p.getWritablePage(bt.rootPage)
		require.NoError(t, gerr)

		ierr := bt.insertIntoPage(pg, k, v)
		require.NoError(t, ierr)
		p.releasePage(pg)
	}

	// Verify all entries are retrievable
	for i := 0; i < 500; i++ {
		k := fmt.Appendf(nil, "key-%06d", i)
		v, gerr := bt.Get(k)
		require.NoError(t, gerr, "key %s not found", k)
		expected := fmt.Appendf(nil, "val-%06d", i)
		assert.Equal(t, expected, v)
	}
}

// TestDeep_InsertIntoParentSmallPage exercises insertIntoParent with a small
// page size to force more frequent splits and deeper trees.
func TestDeep_InsertIntoParentSmallPage(t *testing.T) {
	resetPageBufferPool()
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "t.db"), 512, 200, true)
	require.NoError(t, p.open())
	_, slot, err := p.beginRead()
	require.NoError(t, err)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	t.Cleanup(func() {
		_ = p.rollback()
		p.endRead(slot)
		_ = p.close()
	})

	rootPg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: rootPg.pgno, writable: true}

	rootPg.header.pageType = pageTypeLeafIdx
	rootPg.header.cellContentOff = uint16(p.usableSize())
	hdr := 0
	if rootPg.pgno == 1 {
		hdr = dbHeaderSize
	}
	rootPg.header.serialize(rootPg.data[hdr:])
	p.releasePage(rootPg)

	// With 512-byte pages, splits happen much more frequently.
	// We need enough entries to create 3+ levels so that non-root leaf
	// splits trigger insertIntoParent's traversal path.
	// ~15 entries/leaf, ~30 cells/interior page.
	// 30 children * 15 entries = 450 entries fills level 1.
	// After that, root splits into 2 interior pages under a new root.
	// Then leaf splits trigger insertIntoParent traversal.
	for i := 0; i < 800; i++ {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "v-%04d", i)

		pg, gerr := p.getWritablePage(bt.rootPage)
		require.NoError(t, gerr)

		ierr := bt.insertIntoPage(pg, k, v)
		require.NoError(t, ierr)
		p.releasePage(pg)
	}

	// Verify
	for i := 0; i < 800; i++ {
		k := fmt.Appendf(nil, "key-%04d", i)
		v, gerr := bt.Get(k)
		require.NoError(t, gerr, "key %s not found", k)
		expected := fmt.Appendf(nil, "v-%04d", i)
		assert.Equal(t, expected, v)
	}
}

// =============================================================================
// GROUP E: Overflow key handling in search (L567-599)
// Tests searchLeafWithOverflow with keys larger than maxLocal
// =============================================================================

// TestDeep_OverflowKeySearch inserts keys that are larger than a page can hold
// locally, forcing the overflow key reading path in searchLeafWithOverflow.
func TestDeep_OverflowKeySearch(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// maxLocal for 512 = ((512-12)*64/255)-23 = 102
	// So keys + values > 102 will overflow.
	// Use large keys (200 bytes) to force key overflow specifically.
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("data")
	require.NoError(t, err)

	// Insert several overflow keys
	var keys [][]byte
	for i := 0; i < 20; i++ {
		prefix := fmt.Appendf(nil, "bigkey-%04d-", i)
		k := append(prefix, bytes.Repeat([]byte("K"), 200-len(prefix))...)
		v := []byte(fmt.Sprintf("val-%d", i))
		keys = append(keys, bytes.Clone(k))
		require.NoError(t, tx2.Put(ns2, k, v))
	}
	require.NoError(t, tx2.Commit())

	// Search for each key - this exercises the overflow key comparison
	// paths in searchLeafWithOverflow (L567-599)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns3, err := db.getNamespaceLocked("data")
	require.NoError(t, err)

	for i, k := range keys {
		val, gerr := rtx.Get(ns3, k)
		require.NoError(t, gerr, "key index %d not found", i)
		assert.Equal(t, fmt.Sprintf("val-%d", i), string(val))
	}
}

// TestDeep_OverflowKeySearchPrefixComparison exercises the prefix comparison
// path where the prefix alone determines ordering (L585-592).
func TestDeep_OverflowKeySearchPrefixComparison(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("data")
	require.NoError(t, err)

	// Insert overflow keys with distinct prefixes so prefix comparison
	// can determine ordering without reading overflow.
	// Key format: "A" + padding (200 bytes), "B" + padding, etc.
