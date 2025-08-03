package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// =============================================================================
// Area 1: tryMergeLeaf left-direction merge (mergeRight=false)
// Target: btree.go L2259-2262 (keepPgno=siblingPgno, freePgno=leafPgno)
//
// The left merge happens when the leaf being merged IS the rightChild of the
// parent interior page. In that case, the sibling is to the left (the last
// cell's leftChild), mergeRight=false, and the sibling page is kept while
// the leaf page is freed.
// =============================================================================

// TestMergeCursor_TryMergeLeafLeftDirection directly calls tryMergeLeaf with
// the rightChild of a parent interior page. After deleting enough entries from
// the rightmost leaf, the merge condition is met and the left-merge path
// (mergeRight=false) is taken.
func TestMergeCursor_TryMergeLeafLeftDirection(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert enough keys to create a multi-level tree with 512-byte pages.
	// With 4-byte keys and small values, each leaf holds ~15-20 entries.
	putN(t, db, "t1", 60, 10)

	// Delete the highest keys (which live in the rightmost leaf) to make
	// the rightmost leaf sparse enough to merge with its left sibling.
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 45; i <= 60; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns, key)
	}
	require.NoError(t, tx2.Commit())

	// Now open a write tx and call tryMergeLeaf directly on the rightChild
	// of the root (or an interior parent).
	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	bt := &btree{pager: db.pager, rootPage: ns2.rootPage, writable: true, walMaxFrame: tx3.walMaxFrame}

	// Navigate to the rightmost leaf: follow rightChild pointers down.
	pg, err := bt.getPage(bt.rootPage)
	require.NoError(t, err)

	var pathBuf [8]pathEntry
	path := pathBuf[:0]
	for pg.header.isInterior() {
		nCell := pg.header.cellCount
		path = append(path, pathEntry{pgno: pg.pgno, cellIdx: nCell, nCell: nCell})
		rightChild := pg.header.rightChild
		bt.pager.releasePage(pg)
		pg, err = bt.getPage(rightChild)
		require.NoError(t, err)
	}
	// pg is now the rightmost leaf page
	require.False(t, pg.header.isInterior(), "expected a leaf page")
	leafPgno := pg.pgno
	bt.pager.releasePage(pg)

	// Verify this leaf IS the rightChild of its parent
	if len(path) > 0 {
		parentPgno := path[len(path)-1].pgno
		parentPg, perr := bt.getPage(parentPgno)
		require.NoError(t, perr)
		assert.Equal(t, leafPgno, parentPg.header.rightChild,
			"the rightmost leaf should be the parent's rightChild")
		bt.pager.releasePage(parentPg)
	}

	// Call tryMergeLeaf on the rightChild leaf. Since it IS the rightChild,
	// mergeRight will be false and the left-merge path will be taken.
	err = bt.tryMergeLeaf(leafPgno, path)
	require.NoError(t, err)

	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())

	remaining := countKeys(t, db, "t1")
	assert.Equal(t, 44, remaining)
}

// TestMergeCursor_TryMergeLeafLeftDirectionSmallPage uses an even smaller
// dataset to ensure the left-merge path works when the rightChild has very
// few cells remaining.
func TestMergeCursor_TryMergeLeafLeftDirectionSmallPage(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert keys with slightly larger values to fill pages faster.
	putN(t, db, "t1", 40, 20)

	// Delete a range from the end to make the rightmost leaf sparse
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 30; i <= 40; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns, key)
	}
	require.NoError(t, tx2.Commit())

	// Now call tryMergeLeaf on the rightChild
	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	bt := &btree{pager: db.pager, rootPage: ns2.rootPage, writable: true, walMaxFrame: tx3.walMaxFrame}

	pg, err := bt.getPage(bt.rootPage)
	require.NoError(t, err)
	var pathBuf [8]pathEntry
	path := pathBuf[:0]
	for pg.header.isInterior() {
		nCell := pg.header.cellCount
		path = append(path, pathEntry{pgno: pg.pgno, cellIdx: nCell, nCell: nCell})
		rc := pg.header.rightChild
		bt.pager.releasePage(pg)
		pg, err = bt.getPage(rc)
		require.NoError(t, err)
	}
	leafPgno := pg.pgno
	bt.pager.releasePage(pg)

	err = bt.tryMergeLeaf(leafPgno, path)
	require.NoError(t, err)

	require.NoError(t, tx3.Commit())
