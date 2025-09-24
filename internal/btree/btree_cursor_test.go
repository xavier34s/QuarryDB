package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// setupCorruptDB creates a populated DB, checkpoints, closes, removes WAL
// files, and returns (path, fileBytes). The caller can corrupt fileBytes,
// write them back, and re-open the DB.
func setupCorruptDBForDelCur(t *testing.T, pageSize uint32, populate func(db *DB)) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: pageSize})
	require.NoError(t, err)
	populate(db)
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return path, data
}

// =============================================================================
// Delete function coverage (L2026-2115)
// =============================================================================

// TestDelCurCov_DeleteHighFragRebuild triggers the needsRebuild=true path
// (L2105-2108) by accumulating >60 bytes of fragmentation from non-boundary
// cell deletions.
func TestDelCurCov_DeleteHighFragRebuild(t *testing.T) {
	db := tempDBWithPageSize(t, 4096)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// Insert keys with values large enough that each cell > 20 bytes.
	// Each cell = varint(keyLen) + varint(valLen) + key + value ~ 2+1+4+30 = 37 bytes.
	// Deleting 2 non-boundary cells: 2*37 = 74 > 60 triggers rebuild.
	for i := 0; i < 50; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := make([]byte, 30)
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// Delete in separate single-key txns from the middle
	for round := 0; round < 4; round++ {
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(10+round))
		require.NoError(t, tx2.Delete(ns2, key))
		require.NoError(t, tx2.Commit())
	}
	require.NoError(t, db.IntegrityCheck())
}

// TestDelCurCov_DeleteHighFragRebuildSmallPage uses a tiny page size and many
// deletions of non-boundary cells to reliably trigger the needsRebuild path.
func TestDelCurCov_DeleteHighFragRebuildSmallPage(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 20; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := make([]byte, 14) // cell ~ 20 bytes
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// Delete middle keys in a single tx to accumulate fragBytes > 60
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 5; i < 15; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns2, key)
	}
	require.NoError(t, tx2.Commit())
	require.NoError(t, db.IntegrityCheck())
}

// TestDelCurCov_DeleteOverflowFastPath triggers the overflow chain free in
// the fast path (L2111-2115).
func TestDelCurCov_DeleteOverflowFastPath(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 10)))
	}
	overflowKey := binary.BigEndian.AppendUint32(nil, uint32(100))
	require.NoError(t, tx.Put(ns, overflowKey, make([]byte, 400)))
	require.NoError(t, tx.Commit())

	// Delete only the overflow key
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx2.Delete(ns2, overflowKey))
	require.NoError(t, tx2.Commit())
	require.NoError(t, db.IntegrityCheck())
	require.Equal(t, 3, countKeys(t, db, "t1"))
}

// TestDelCurCov_DeleteParseLeafCellError triggers parseLeafCellWithSize error
// after key search in Delete (L2071-2074).
func TestDelCurCov_DeleteParseLeafCellError(t *testing.T) {
	path, data := setupCorruptDBForDelCur(t, 4096, func(db *DB) {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := tx.CreateNamespace("t1")
		require.NoError(t, err)
		for i := 0; i < 10; i++ {
			key := binary.BigEndian.AppendUint32(nil, uint32(i))
			require.NoError(t, tx.Put(ns, key, make([]byte, 50)))
		}
		require.NoError(t, tx.Commit())
	})

	pageSize := 4096
	corrupted := false
	for pgno := 2; pgno <= len(data)/pageSize; pgno++ {
		offset := (pgno - 1) * pageSize
		if offset+8 > len(data) {
			break
		}
		pageType := data[offset]
		if pageType == pageTypeLeafIdx {
			cellCount := int(binary.BigEndian.Uint16(data[offset+3 : offset+5]))
			if cellCount > 2 {
				// Corrupt the 2nd cell's keyLen varint to be invalid
				cpBase := offset + 8
				cellPtr := int(binary.BigEndian.Uint16(data[cpBase+2 : cpBase+4]))
				cellOff := (pgno-1)*pageSize + cellPtr
				if cellOff > 0 && cellOff+4 < len(data) {
					data[cellOff] = 0xFF
					data[cellOff+1] = 0xFF
					data[cellOff+2] = 0xFF
					data[cellOff+3] = 0xFF
					corrupted = true
				}
			}
			break
		}
	}
	if !corrupted {
		t.Skip("no leaf page found to corrupt")
	}
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	tx, err := db2.BeginWrite()
	require.NoError(t, err)
	ns, err := db2.getNamespaceLocked("t1")
	if err != nil {
		_ = tx.Rollback()
		return
	}
	key := binary.BigEndian.AppendUint32(nil, uint32(1))
	err = tx.Delete(ns, key)
	if err != nil {
		_ = tx.Rollback()
	} else {
		_ = tx.Commit()
	}
}

// TestDelCurCov_DeleteInteriorDescentGetPageError triggers getPage(childPgno)
// error during interior descent in Delete (L2044-2046).
func TestDelCurCov_DeleteInteriorDescentGetPageError(t *testing.T) {
	path, data := setupCorruptDBForDelCur(t, 4096, func(db *DB) {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := tx.CreateNamespace("t1")
		require.NoError(t, err)
		for i := 0; i < 200; i++ {
			key := binary.BigEndian.AppendUint32(nil, uint32(i))
			require.NoError(t, tx.Put(ns, key, make([]byte, 100)))
		}
		require.NoError(t, tx.Commit())
	})

	pageSize := 4096
	corrupted := false
	for pgno := 2; pgno <= len(data)/pageSize; pgno++ {
		offset := (pgno - 1) * pageSize
		if offset+12 > len(data) {
			break
		}
		pageType := data[offset]
		if pageType == pageTypeIntIdx {
			cellCount := int(binary.BigEndian.Uint16(data[offset+3 : offset+5]))
			if cellCount > 0 {
				cpBase := offset + 12
				cellPtr := int(binary.BigEndian.Uint16(data[cpBase : cpBase+2]))
				cellOff := (pgno-1)*pageSize + cellPtr
				if cellOff+4 <= len(data) {
					// Set leftChild to invalid page number
					binary.BigEndian.PutUint32(data[cellOff:cellOff+4], 0xFFFFFFFF)
					corrupted = true
				}
			}
			break
		}
	}
	if !corrupted {
		t.Skip("no interior page found to corrupt")
	}
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	tx, err := db2.BeginWrite()
	require.NoError(t, err)
	ns, err := db2.getNamespaceLocked("t1")
	if err != nil {
		_ = tx.Rollback()
		return
	}
	key := binary.BigEndian.AppendUint32(nil, uint32(1))
	err = tx.Delete(ns, key)
	if err != nil {
		_ = tx.Rollback()
	} else {
		_ = tx.Commit()
	}
}

// =============================================================================
// tryMergeLeaf coverage (L2137-2276)
// =============================================================================

// TestDelCurCov_TryMergeLeafDirectExercise exercises tryMergeLeaf including
// the left-merge path by targeting the rightChild leaf.
func TestDelCurCov_TryMergeLeafDirectExercise(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 80, 10)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 65; i <= 80; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns, key)
	}
	require.NoError(t, tx2.Commit())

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
	require.NoError(t, db.IntegrityCheck())
}

// TestDelCurCov_TryMergeLeafEmptyPath exercises tryMergeLeaf with empty path
// (L2162-2164).
func TestDelCurCov_TryMergeLeafEmptyPath(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 10)))
	}
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	bt := &btree{pager: db.pager, rootPage: ns2.rootPage, writable: true, walMaxFrame: tx2.walMaxFrame}
	err = bt.tryMergeLeaf(bt.rootPage, nil)
	require.NoError(t, err)
	require.NoError(t, tx2.Commit())
}

// =============================================================================
// removeChildFromParent coverage (L2280-2396)
// =============================================================================

// TestDelCurCov_RemoveChildFromParentViaHeavyDelete exercises
// removeChildFromParent by deleting all keys from a multi-level tree.
func TestDelCurCov_RemoveChildFromParentViaHeavyDelete(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 300, 8)

	for batch := 0; batch < 30; batch++ {
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		for i := batch*10 + 1; i <= (batch+1)*10; i++ {
			key := binary.BigEndian.AppendUint32(nil, uint32(i))
			_ = tx2.Delete(ns2, key)
		}
		require.NoError(t, tx2.Commit())
	}
	require.NoError(t, db.IntegrityCheck())
	require.Equal(t, 0, countKeys(t, db, "t1"))
}

// TestDelCurCov_RemoveChildRightChildPath exercises the path where the
// rightChild is being removed (L2308-2316).
func TestDelCurCov_RemoveChildRightChildPath(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 100, 8)

	for batch := 0; batch < 5; batch++ {
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		for i := 100 - batch*20; i > 100-(batch+1)*20; i-- {
			key := binary.BigEndian.AppendUint32(nil, uint32(i))
			_ = tx2.Delete(ns2, key)
		}
		require.NoError(t, tx2.Commit())
	}
	require.NoError(t, db.IntegrityCheck())
	require.Equal(t, 0, countKeys(t, db, "t1"))
}

// TestDelCurCov_RootCollapseInterior exercises the root collapse path
// (L2325-2346).
func TestDelCurCov_RootCollapseInterior(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 60, 8)

	// Verify root is interior
	func() {
		rtx, err := db.BeginRead()
		require.NoError(t, err)
		ns3, _ := db.getNamespaceLocked("t1")
		bt := &btree{pager: db.pager, rootPage: ns3.rootPage, walMaxFrame: rtx.walMaxFrame}
		pg, err := bt.getPage(bt.rootPage)
		require.NoError(t, err)
		isInt := pg.header.isInterior()
		bt.pager.releasePage(pg)
		require.NoError(t, rtx.Rollback())
		if !isInt {
			t.Skip("root is not interior with 60 keys at 512-byte pages")
		}
	}()

	for i := 1; i <= 55; i++ {
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns2, key)
		require.NoError(t, tx2.Commit())
	}
	require.NoError(t, db.IntegrityCheck())
	require.Equal(t, 5, countKeys(t, db, "t1"))
}

// TestDelCurCov_NonRootEmptyInterior exercises the non-root empty interior
// page removal path (L2354-2360).
func TestDelCurCov_NonRootEmptyInterior(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Use many keys with larger values to force 3 levels on 512-byte pages
	n := 2000
	putN(t, db, "t1", n, 4)

	func() {
		rtx, err := db.BeginRead()
		require.NoError(t, err)
		ns3, _ := db.getNamespaceLocked("t1")
		bt := &btree{pager: db.pager, rootPage: ns3.rootPage, walMaxFrame: rtx.walMaxFrame}
		depth := measureTreeDepth(t, bt, bt.rootPage)
		require.NoError(t, rtx.Rollback())
		if depth < 3 {
			t.Skipf("tree depth is %d (wanted 3+)", depth)
		}
	}()

	// Delete all entries one by one in separate txns.
	// This exercises the non-root empty interior path when an interior page
	// (that is NOT the root) becomes empty after its last child is removed.
	for i := 1; i <= n; i++ {
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns2, key)
		require.NoError(t, tx2.Commit())
	}
	require.NoError(t, db.IntegrityCheck())
	require.Equal(t, 0, countKeys(t, db, "t1"))
}

// TestCursorEmptyInteriorRootInvariant pins the 0-cell-interior-root contract,
// mirroring SQLite's moveToRoot (btree.c:5606-5613): the shape is a legal
// "virtual root" ONLY on page 1 (where collapseSingleChild may skip the
// balance-shallower collapse because the child cannot absorb the 100-byte
// header offset); on any other page a 0-cell interior root is corruption
// (`if( pRoot->pgno!=1 ) return SQLITE_CORRUPT_BKPT`, btree.c:5610). The test
// pins both halves of that contract:
//
//  1. Synthetic non-page-1 shape: a hand-built 0-cell interior root whose
//     rightChild leads to real data must be rejected as ErrCorrupt by BOTH
//     First and Last — never silently reported empty (which would hide live
//     data) and never traversed as if valid.
//
//  2. The production invariant itself: a heavy, realistic delete cascade over a
//     3-level tree, asserting after every commit that the full forward
//     iteration (First+Next) returns the exact, complete remaining set. If any
//     delete ever left a 0-cell interior root above live data on the leftmost
//     path, First/Next would error or under-report here and the test would fail.
//
// The page-1 half of the contract (degenerate master root routed via
// rightChild) is exercised by TestDeleteNamespaceMasterRootCollapse.
func TestCursorEmptyInteriorRootInvariant(t *testing.T) {
	// ---- Part 1: synthetic 0-cell interior NON-page-1 root over data ----
	func() {
		p := tempPager(t)
		rootPg, err := p.allocatePage()
		require.NoError(t, err)
		leafPg, err := p.allocatePage()
		require.NoError(t, err)

		bt := &btree{pager: p, rootPage: rootPg.pgno, writable: true}

		// Populate the leaf with real, ordered key/value pairs.
		leafKeys := [][]byte{
			binary.BigEndian.AppendUint32(nil, 1),
			binary.BigEndian.AppendUint32(nil, 2),
			binary.BigEndian.AppendUint32(nil, 3),
		}
		leafCells := make([]cellData, len(leafKeys))
		for i, k := range leafKeys {
			leafCells[i] = cellData{key: k, value: bytes.Repeat([]byte("v"), 8)}
		}
		require.NoError(t, bt.rebuildLeafPage(leafPg, leafCells))

		// Root: 0-cell interior whose rightChild points at the populated leaf.
		require.NoError(t, bt.rebuildInteriorPage(rootPg, nil, leafPg.pgno))
		require.Equal(t, uint16(0), rootPg.header.cellCount)
		require.True(t, rootPg.header.isInterior())

		p.releasePage(leafPg)
		p.releasePage(rootPg)

		// A 0-cell interior root on a non-page-1 page is corruption
		// (btree.c:5610): both First and Last must reject it rather than
		// report an empty tree (hiding the live subtree) or traverse it.
		curLast := bt.NewCursor()
		require.ErrorIs(t, curLast.Last(), ErrCorrupt, "Last must reject a non-page-1 0-cell interior root")
		require.False(t, curLast.Valid())

		curFirst := bt.NewCursor()
		require.ErrorIs(t, curFirst.First(), ErrCorrupt, "First must reject a non-page-1 0-cell interior root")
		require.False(t, curFirst.Valid())

		// Seek descends via searchInterior, which applies the same gate.
		curSeek := bt.NewCursor()
		require.ErrorIs(t, curSeek.Seek(leafKeys[0]), ErrCorrupt, "Seek must reject a non-page-1 0-cell interior root")
		require.False(t, curSeek.Valid())
	}()

	// ---- Part 2: production Delete cascade never lands on such a root ----
	//
	// Build a 3-level tree, then delete in batches. After every commit, the
	// full forward iteration (First+Next, via countKeys) and a manual key-by-key
	// walk must both return the exact remaining set. A 0-cell interior root over
	// live data on the leftmost path would make First/Next under-report and fail
	// these assertions.
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	const total = 600
	putN(t, db, "t1", total, 10)

	// Confirm we actually built a multi-level tree (otherwise the invariant is
	// vacuous for this run).
	func() {
		rtx, err := db.BeginRead()
		require.NoError(t, err)
		ns, _ := db.getNamespaceLocked("t1")
		bt := &btree{pager: db.pager, rootPage: ns.rootPage, walMaxFrame: rtx.walMaxFrame}
		depth := measureTreeDepth(t, bt, bt.rootPage)
		require.NoError(t, rtx.Rollback())
		require.GreaterOrEqual(t, depth, 2, "expected a multi-level tree")
	}()

	remaining := total
	for batch := 0; batch < total/10; batch++ {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		for i := batch*10 + 1; i <= batch*10+10; i++ {
			require.NoError(t, tx.Delete(ns, binary.BigEndian.AppendUint32(nil, uint32(i))))
			remaining--
		}
		require.NoError(t, tx.Commit())

		// Tree stays structurally valid (IntegrityCheck descends 0-cell
		// interior rightChildren, so it would still pass even if one existed —
		// the First/Next walk below is what actually pins the invariant).
		require.NoError(t, db.IntegrityCheck())

		// Full forward iteration must see exactly the remaining keys, in order,
		// with no gap — proving no live data hides behind a 0-cell interior root
		// that First/Next skipped.
		require.Equal(t, remaining, countKeys(t, db, "t1"))

		rtx, err := db.BeginRead()
		require.NoError(t, err)
		ns2, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		cur := rtx.NewCursor(ns2)
		want := uint32(batch*10 + 11) // smallest key not yet deleted
		walked := 0
		for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
			k, kerr := cur.Key()
			require.NoError(t, kerr)
			require.Equal(t, binary.BigEndian.AppendUint32(nil, want), k)
			want++
			walked++
		}
		require.NoError(t, rtx.Rollback())
		require.Equal(t, remaining, walked)
	}
	require.Equal(t, 0, remaining)
	require.Equal(t, 0, countKeys(t, db, "t1"))
}

