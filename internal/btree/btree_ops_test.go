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
// SetDebugOverflowReadErrors — 0% -> 100%
// =============================================================================

func TestSetDebugOverflowReadErrors(t *testing.T) {
	SetDebugOverflowReadErrors(true)
	assert.Equal(t, int32(1), debugOverflowReadErrors.Load())
	SetDebugOverflowReadErrors(false)
	assert.Equal(t, int32(0), debugOverflowReadErrors.Load())
}

// =============================================================================
// trace function — no-op in default build (debugTrace is const false)
// Full trace coverage requires building with -tags=debugtrace
// =============================================================================

func TestTraceFunction(t *testing.T) {
	// In the default build, trace() is a no-op and debugTrace is const false.
	// Just verify it doesn't panic.
	trace("this should be a no-op: %d", 42)
	assert.False(t, debugTrace)
}

// =============================================================================
// Previous cursor method — 0% -> 100%
// =============================================================================

func TestCursorPrevious(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 500)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, _ := db.getNamespaceLocked("data")
	cur := rtx.NewCursor(ns2)

	require.NoError(t, cur.Last())
	require.True(t, cur.Valid())
	k, _ := cur.Key()
	assert.Equal(t, []byte("key-0499"), k)

	require.NoError(t, cur.Previous())
	require.True(t, cur.Valid())
	k, _ = cur.Key()
	assert.Equal(t, []byte("key-0498"), k)

	var collected []string
	for cur.Valid() {
		k, kerr := cur.Key()
		require.NoError(t, kerr)
		collected = append(collected, string(k))
		require.NoError(t, cur.Previous())
	}
	assert.Len(t, collected, 499)
	assert.Equal(t, "key-0498", collected[0])
	assert.Equal(t, "key-0000", collected[len(collected)-1])
}

func TestCursorPreviousSingleKey(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("only"), []byte("one")))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, _ := db.getNamespaceLocked("data")
	cur := rtx.NewCursor(ns2)

	require.NoError(t, cur.Last())
	require.True(t, cur.Valid())

	require.NoError(t, cur.Previous())
	assert.False(t, cur.Valid())
}

func TestCursorPreviousOnInvalid(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	cur := rtx.NewCursor(ns)
	require.NoError(t, cur.Previous())
	assert.False(t, cur.Valid())
}

func TestCursorPreviousFromFirst(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 50)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, _ := db.getNamespaceLocked("data")
	cur := rtx.NewCursor(ns2)

	require.NoError(t, cur.First())
	require.True(t, cur.Valid())

	require.NoError(t, cur.Previous())
	assert.False(t, cur.Valid())
}

// =============================================================================
// insertIntoPage / insertIntoLeaf / insertIntoInterior — 0% -> 100%
// =============================================================================

func TestInsertIntoPageAndInterior(t *testing.T) {
	p := tempPager(t)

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

	for i := 0; i < 200; i++ {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)

		pg, gerr := p.getWritablePage(bt.rootPage)
		require.NoError(t, gerr)

		ierr := bt.insertIntoPage(pg, k, v)
		require.NoError(t, ierr)
		p.releasePage(pg)
	}

	for i := 0; i < 200; i++ {
		k := fmt.Appendf(nil, "key-%04d", i)
		v, gerr := bt.Get(k)
		require.NoError(t, gerr, "key %s not found", k)
		expected := fmt.Appendf(nil, "val-%04d", i)
		assert.Equal(t, expected, v)
	}
}

// =============================================================================
// leafUsedSpace — 0% -> 100%
// =============================================================================

func TestLeafUsedSpace(t *testing.T) {
	p := tempPager(t)

	rootPg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: rootPg.pgno, writable: true}

	err = bt.rebuildLeafPage(rootPg, nil)
	require.NoError(t, err)

	used := bt.leafUsedSpace(rootPg)
	assert.True(t, used > 0)

	cells := []cellData{
		{key: []byte("key1"), value: []byte("val1")},
		{key: []byte("key2"), value: []byte("val2")},
	}
	err = bt.rebuildLeafPage(rootPg, cells)
	require.NoError(t, err)

	used2 := bt.leafUsedSpace(rootPg)
	assert.True(t, used2 > used)

	p.releasePage(rootPg)
}

func TestLeafUsedSpaceCorruptPage(t *testing.T) {
	p := tempPager(t)

	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	bt.rebuildLeafPage(pg, []cellData{{key: []byte("k"), value: []byte("v")}})

	// Set cellContentOff to a value larger than usable size to trigger the
	// corruption error path in contentAreaOffset, which makes leafUsedSpace
	// return usablePageSize.
	pg.header.cellContentOff = uint16(bt.usablePageSize()) + 1
	hdr := 0
	if pg.pgno == 1 {
		hdr = dbHeaderSize
	}
	pg.header.serialize(pg.data[hdr:])

	used := bt.leafUsedSpace(pg)
	assert.Equal(t, bt.usablePageSize(), used)

	p.releasePage(pg)
}

// =============================================================================
// tryMergeLeaf — 0% -> 100%
// =============================================================================

func TestTryMergeLeaf(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 50, 50)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 2; i <= 48; i += 2 {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx2.Delete(ns, key))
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
	searchKey := binary.BigEndian.AppendUint32(nil, uint32(3))

	for pg.header.isInterior() {
		nCell := pg.header.cellCount
		childPgno, cellIdx, _ := bt.searchInterior(pg, searchKey)
		path = append(path, pathEntry{pgno: pg.pgno, cellIdx: uint16(cellIdx), nCell: nCell})
		bt.pager.releasePage(pg)
		pg, err = bt.getPage(childPgno)
		require.NoError(t, err)
	}
	leafPgno := pg.pgno
	bt.pager.releasePage(pg)

	err = bt.tryMergeLeaf(leafPgno, path)
	require.NoError(t, err)

	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())

	remaining := countKeys(t, db, "t1")
	assert.Equal(t, 26, remaining)
}

func TestTryMergeLeafEmptyPath(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 5, 10)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	bt := &btree{pager: db.pager, rootPage: ns.rootPage, writable: true, walMaxFrame: tx2.walMaxFrame}

	err = bt.tryMergeLeaf(bt.rootPage, nil)
	assert.NoError(t, err)

	require.NoError(t, tx2.Commit())
}

func TestTryMergeLeafNoFit(t *testing.T) {
	// Regression test for tryMergeLeaf-overflow-double-ref bug (BUGS.md).
	// With 512-byte pages and 100-byte values, cells require overflow pages.
	// Calling tryMergeLeaf on two leaves whose combined content exceeds one
	// page must return nil (no merge) WITHOUT freeing overflow chains.
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert 60 rows with 100-byte values to force overflow pages.
	putN(t, db, "t1", 60, 100)

	// Delete key 1 to leave a partially-empty leaf.
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	key1 := binary.BigEndian.AppendUint32(nil, 1)
	require.NoError(t, tx2.Delete(ns, key1))
	require.NoError(t, tx2.Commit())

	// Find the leaf containing key 2 and call tryMergeLeaf.
	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	bt := &btree{pager: db.pager, rootPage: ns.rootPage, writable: true, walMaxFrame: tx3.walMaxFrame}

	searchKey := binary.BigEndian.AppendUint32(nil, 2)
	pg, err := bt.getPage(bt.rootPage)
	require.NoError(t, err)
	var pathBuf [8]pathEntry
	path := pathBuf[:0]
	for pg.header.isInterior() {
		nCell := pg.header.cellCount
		childPgno, cellIdx, _ := bt.searchInterior(pg, searchKey)
		path = append(path, pathEntry{pgno: pg.pgno, cellIdx: uint16(cellIdx), nCell: nCell})
		bt.pager.releasePage(pg)
		pg, err = bt.getPage(childPgno)
		require.NoError(t, err)
	}
	leafPgno := pg.pgno
	bt.pager.releasePage(pg)

	// tryMergeLeaf should return nil (doesn't fit) with no side effects.
	err = bt.tryMergeLeaf(leafPgno, path)
	assert.NoError(t, err)

	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 59, countKeys(t, db, "t1"))
}

func TestTryMergeLeafRightChild(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 40, 50)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 30; i <= 40; i++ {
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
	searchKey := binary.BigEndian.AppendUint32(nil, uint32(29))
	for pg.header.isInterior() {
		nCell := pg.header.cellCount
		childPgno, cellIdx, _ := bt.searchInterior(pg, searchKey)
		path = append(path, pathEntry{pgno: pg.pgno, cellIdx: uint16(cellIdx), nCell: nCell})
		bt.pager.releasePage(pg)
		pg, err = bt.getPage(childPgno)
		require.NoError(t, err)
	}
	leafPgno := pg.pgno
	bt.pager.releasePage(pg)

	err = bt.tryMergeLeaf(leafPgno, path)
	assert.NoError(t, err)

	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// removeChildFromParent — rightChild branch
// =============================================================================

func TestRemoveChildFromParentRightChild(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 40, 50)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 35; i <= 40; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		_ = tx2.Delete(ns, key)
	}
	require.NoError(t, tx2.Commit())

	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// Delete — fragmentation + overflow branches
// =============================================================================

func TestDeleteFragmentationRebuild(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 30, 30)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 2; i <= 10; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx2.Delete(ns, key))
	}
	require.NoError(t, tx2.Commit())
	require.NoError(t, db.IntegrityCheck())
}

func TestDeleteContentAreaBoundary(t *testing.T) {
	db := tempDBWithPageSize(t, 4096)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 5, 10)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	key := binary.BigEndian.AppendUint32(nil, uint32(5))
	require.NoError(t, tx2.Delete(ns, key))
	require.NoError(t, tx2.Commit())

	assert.Equal(t, 4, countKeys(t, db, "t1"))
}

func TestDeleteOverflowCell(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx2.Put(ns, []byte("big"), bytes.Repeat([]byte("X"), 800)))
	require.NoError(t, tx2.Put(ns, []byte("small"), []byte("v")))
	require.NoError(t, tx2.Commit())

	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx3.Delete(ns2, []byte("big")))
	require.NoError(t, tx3.Commit())

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 1, countKeys(t, db, "t1"))
}

func TestDeleteCollapsesTreeHeight(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 30, 30)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 30; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx2.Delete(ns, key))
	}
	require.NoError(t, tx2.Commit())

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 0, countKeys(t, db, "t1"))
}

// =============================================================================
// leafSplitPoint — branches
// =============================================================================

func TestLeafSplitPointTwoCells(t *testing.T) {
	cells := []cellData{{key: []byte("a"), value: []byte("v")}, {key: []byte("b"), value: []byte("v")}}
	assert.Equal(t, 1, leafSplitPoint(cells, 4096))
}

func TestLeafSplitPointOneCell(t *testing.T) {
	cells := []cellData{{key: []byte("a"), value: []byte("v")}}
	assert.Equal(t, 1, leafSplitPoint(cells, 4096))
}

func TestLeafSplitPointAllFitTarget(t *testing.T) {
	cells := make([]cellData, 5)
	for i := range cells {
		cells[i] = cellData{key: []byte("k"), value: []byte("v")}
	}
	assert.Equal(t, len(cells)-1, leafSplitPoint(cells, 65536))
}

func TestLeafSplitPointSmallPage(t *testing.T) {
	cells := make([]cellData, 10)
	for i := range cells {
		cells[i] = cellData{key: bytes.Repeat([]byte("k"), 50), value: bytes.Repeat([]byte("v"), 50)}
	}
	idx := leafSplitPoint(cells, 512)
	assert.True(t, idx >= 1 && idx < len(cells))
}

// =============================================================================
// interiorSplitPoint — branches
// =============================================================================

func TestInteriorSplitPointTwoCells(t *testing.T) {
	cells := []cellData{{leftChild: 1, key: []byte("a")}, {leftChild: 2, key: []byte("b")}}
	assert.Equal(t, 1, interiorSplitPoint(cells, 4096))
}

func TestInteriorSplitPointOneCell(t *testing.T) {
	cells := []cellData{{leftChild: 1, key: []byte("a")}}
	assert.Equal(t, 0, interiorSplitPoint(cells, 4096))
}

func TestInteriorSplitPointAllFit(t *testing.T) {
	cells := make([]cellData, 5)
	for i := range cells {
		cells[i] = cellData{leftChild: uint32(i + 1), key: []byte("k")}
	}
	idx := interiorSplitPoint(cells, 65536)
	assert.True(t, idx >= 1 && idx <= len(cells)-2)
}

// =============================================================================
// searchLeafPage — multi-byte varint branches
// =============================================================================

func TestSearchLeafPageMultiByteVarint(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	cells := []cellData{
		{key: bytes.Repeat([]byte("a"), 130), value: []byte("v")},
		{key: bytes.Repeat([]byte("b"), 130), value: []byte("v")},
		{key: bytes.Repeat([]byte("c"), 130), value: []byte("v")},
	}
	require.NoError(t, bt.rebuildLeafPage(pg, cells))

	idx, found, serr := searchLeafPage(pg, bytes.Repeat([]byte("b"), 130))
	assert.NoError(t, serr)
	assert.True(t, found)
	assert.Equal(t, 1, idx)

	idx, found, serr = searchLeafPage(pg, bytes.Repeat([]byte("a"), 135))
	assert.NoError(t, serr)
	assert.False(t, found)
	assert.Equal(t, 1, idx)

	p.releasePage(pg)
}

func TestSearchLeafPageMultiByteValLen(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	cells := []cellData{
		{key: []byte("aaa"), value: bytes.Repeat([]byte("v"), 130)},
		{key: []byte("bbb"), value: bytes.Repeat([]byte("v"), 130)},
	}
	require.NoError(t, bt.rebuildLeafPage(pg, cells))

	idx, found, serr := searchLeafPage(pg, []byte("aaa"))
	assert.NoError(t, serr)
	assert.True(t, found)
	assert.Equal(t, 0, idx)

	idx, found, serr = searchLeafPage(pg, []byte("bbb"))
	assert.NoError(t, serr)
	assert.True(t, found)
	assert.Equal(t, 1, idx)

	p.releasePage(pg)
}

// =============================================================================
// interiorCellKey — branches
// =============================================================================

func TestInteriorCellKeyMultiByteVarint(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	longKey := bytes.Repeat([]byte("x"), 200)
	require.NoError(t, bt.rebuildInteriorPage(pg, []cellData{{leftChild: 10, key: longKey}}, 20))

	off := pg.getCellOffset(0)
	key, leftChild, kerr := interiorCellKey(pg.data, int(off))
	assert.NoError(t, kerr)
	assert.Equal(t, uint32(10), leftChild)
	assert.Equal(t, longKey, key)

	p.releasePage(pg)
}

func TestInteriorCellKeyCorrupt(t *testing.T) {
	_, _, err := interiorCellKey(make([]byte, 3), 0)
	assert.ErrorIs(t, err, ErrCorrupt)

	data := make([]byte, 6)
	binary.BigEndian.PutUint32(data[0:4], 10)
	data[4] = 0x50
	data[5] = 0x01
	_, _, err = interiorCellKey(data, 0)
	assert.ErrorIs(t, err, ErrCorrupt)
}

// =============================================================================
// searchInteriorPage/searchInteriorWithOverflow — branches
// =============================================================================

func TestSearchInteriorPageExactMatch(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	cells := []cellData{
		{leftChild: 10, key: []byte("bbb")},
		{leftChild: 20, key: []byte("ddd")},
		{leftChild: 30, key: []byte("fff")},
	}
	bt.rebuildInteriorPage(pg, cells, 40)

	child, idx, serr := searchInteriorPage(pg, []byte("bbb"))
	assert.NoError(t, serr)
	assert.Equal(t, uint32(20), child)
	assert.Equal(t, 1, idx)

	child, idx, serr = searchInteriorPage(pg, []byte("fff"))
	assert.NoError(t, serr)
	assert.Equal(t, uint32(40), child)
	assert.Equal(t, 3, idx)

	p.releasePage(pg)
}

func TestSearchInteriorWithOverflowBranches(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	cells := []cellData{
		{leftChild: 10, key: []byte("mmm")},
		{leftChild: 20, key: []byte("zzz")},
	}
	bt.rebuildInteriorPage(pg, cells, 30)

	usable := p.usableSize()

	child, idx, serr := searchInteriorWithOverflow(pg, []byte("aaa"), usable, p, 0, nil)
	assert.NoError(t, serr)
	assert.Equal(t, uint32(10), child)
	assert.Equal(t, 0, idx)

	child, idx, serr = searchInteriorWithOverflow(pg, []byte("ppp"), usable, p, 0, nil)
	assert.NoError(t, serr)
	assert.Equal(t, uint32(20), child)
	assert.Equal(t, 1, idx)

	child, idx, serr = searchInteriorWithOverflow(pg, []byte("zzz-after"), usable, p, 0, nil)
	assert.NoError(t, serr)
	assert.Equal(t, uint32(30), child)
	assert.Equal(t, 2, idx)

	child, idx, serr = searchInteriorWithOverflow(pg, []byte("mmm"), usable, p, 0, nil)
	assert.NoError(t, serr)
	assert.Equal(t, uint32(20), child)
	assert.Equal(t, 1, idx)

	p.releasePage(pg)
}

// =============================================================================
// leafKeyAt — branches
// =============================================================================

func TestLeafKeyAtMultiByteVarint(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	longKey := bytes.Repeat([]byte("k"), 200)
	require.NoError(t, bt.rebuildLeafPage(pg, []cellData{{key: longKey, value: []byte("v")}}))

	k, err := leafKeyAt(pg, 0)
	assert.NoError(t, err)
	assert.Equal(t, longKey, k)

	p.releasePage(pg)
}

func TestLeafKeyAtShortKeyLongVal(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	require.NoError(t, bt.rebuildLeafPage(pg, []cellData{{key: []byte("abc"), value: bytes.Repeat([]byte("v"), 200)}}))

	k, err := leafKeyAt(pg, 0)
	assert.NoError(t, err)
	assert.Equal(t, []byte("abc"), k)

	p.releasePage(pg)
}

func TestLeafKeyAtCorruptOffset(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}
	bt.rebuildLeafPage(pg, []cellData{{key: []byte("k"), value: []byte("v")}})
	// Corrupt the cell pointer to point beyond page data
	cpOff := pg.cellPointerOffset()
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(len(pg.data)+10))
	_, err = leafKeyAt(pg, 0)
	assert.Error(t, err)
	p.releasePage(pg)
}

// =============================================================================
// AppendValue — branches
// =============================================================================

func TestAppendValueWithBuf(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx.Put(ns2, []byte("key1"), []byte("val1")))
	require.NoError(t, tx.Put(ns2, []byte("key2"), []byte("val2")))
	require.NoError(t, tx.Commit())

	bt := &btree{pager: db.pager, rootPage: ns.rootPage}

	buf := make([]byte, 0, 100)
	buf, err = bt.AppendValue([]byte("key1"), buf)
	require.NoError(t, err)
	assert.Equal(t, []byte("val1"), buf)

	buf, err = bt.AppendValue([]byte("key2"), buf)
	require.NoError(t, err)
	assert.Equal(t, []byte("val1val2"), buf)

	origLen := len(buf)
	buf, err = bt.AppendValue([]byte("missing"), buf)
	assert.ErrorIs(t, err, ErrKeyNotFound)
	assert.Equal(t, origLen, len(buf))
}

func TestAppendValueOverflow(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx.Put(ns2, []byte("bigkey"), bytes.Repeat([]byte("V"), 5000)))
	require.NoError(t, tx.Commit())

	bt := &btree{pager: db.pager, rootPage: ns.rootPage}

	buf := make([]byte, 0, 10000)
	buf, err = bt.AppendValue([]byte("bigkey"), buf)
	require.NoError(t, err)
	assert.Equal(t, bytes.Repeat([]byte("V"), 5000), buf)
}

func TestAppendValueOverflowMultiLevel(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := 0; i < 50; i++ {
		k := fmt.Appendf(nil, "key-%03d", i)
		v := bytes.Repeat([]byte(fmt.Sprintf("%d", i%10)), 2000)
		require.NoError(t, tx.Put(ns2, k, v))
	}
	require.NoError(t, tx.Commit())

	bt := &btree{pager: db.pager, rootPage: ns.rootPage}

	var buf []byte
	buf, err = bt.AppendValue([]byte("key-025"), buf)
	require.NoError(t, err)
	assert.Equal(t, bytes.Repeat([]byte("5"), 2000), buf)
}

// =============================================================================
// Has — multi-level
// =============================================================================

func TestHasMultiLevel(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 500)

	bt := &btree{pager: db.pager, rootPage: ns.rootPage}
	exists, err := bt.Has([]byte("key-0250"))
	require.NoError(t, err)
	assert.True(t, exists)

	exists, err = bt.Has([]byte("key-9999"))
	require.NoError(t, err)
	assert.False(t, exists)
}

// =============================================================================
// Put — key too large
// =============================================================================

func TestPutKeyTooLarge(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	err = tx.Put(ns2, make([]byte, maxKeySize+1), []byte("val"))
	assert.ErrorIs(t, err, ErrKeyTooLarge)
	require.NoError(t, tx.Rollback())
	_ = ns
}

// =============================================================================
// collectInteriorCells — overflow branch
// =============================================================================

func TestCollectInteriorCellsWithOverflow(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 0; i < 30; i++ {
		k := make([]byte, 200)
		copy(k, fmt.Appendf(nil, "key-%04d-", i))
		for j := 10; j < len(k); j++ {
			k[j] = byte('a' + (i % 26))
		}
		require.NoError(t, tx2.Put(ns, k, []byte("val")))
	}
	require.NoError(t, tx2.Commit())
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// splitRoot — interior root
// =============================================================================

func TestSplitInteriorRoot(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	putN(t, db, "t1", 200, 10)
	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 200, countKeys(t, db, "t1"))
}

// =============================================================================
// updateLeafCell — branches
// =============================================================================

func TestUpdateLeafCellOverflowToOverflow(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx.Put(ns2, []byte("key"), bytes.Repeat([]byte("A"), 5000)))
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx2.Put(ns3, []byte("key"), bytes.Repeat([]byte("B"), 3000)))
	require.NoError(t, tx2.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns4, _ := db.getNamespaceLocked("data")
	val, err := rtx.Get(ns4, []byte("key"))
	require.NoError(t, err)
	assert.Equal(t, bytes.Repeat([]byte("B"), 3000), val)
	rtx.Rollback()
	_ = ns
}

func TestUpdateLeafCellTriggersSplit(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 20, 10)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx2.Put(ns, binary.BigEndian.AppendUint32(nil, 10), bytes.Repeat([]byte("X"), 800)))
	require.NoError(t, tx2.Commit())
	require.NoError(t, db.IntegrityCheck())
}

func TestUpdateLeafCellFragOverflow(t *testing.T) {
	db := tempDBWithPageSize(t, 4096)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 10; i++ {
		require.NoError(t, tx2.Put(ns, binary.BigEndian.AppendUint32(nil, uint32(i)), bytes.Repeat([]byte("x"), 300)))
	}
	require.NoError(t, tx2.Commit())

	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 10; i++ {
		require.NoError(t, tx3.Put(ns2, binary.BigEndian.AppendUint32(nil, uint32(i)), []byte("t")))
	}
	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// insertIntoLeafWithPath defrag
// =============================================================================

func TestInsertIntoLeafWithPathDefrag(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 15, 40)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 2; i <= 14; i += 2 {
		require.NoError(t, tx2.Delete(ns, binary.BigEndian.AppendUint32(nil, uint32(i))))
	}
	require.NoError(t, tx2.Commit())

	tx3, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 100; i <= 107; i++ {
		require.NoError(t, tx3.Put(ns2, binary.BigEndian.AppendUint32(nil, uint32(i)), bytes.Repeat([]byte("y"), 40)))
	}
	require.NoError(t, tx3.Commit())
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// Seek — past leaf boundary
// =============================================================================

func TestSeekPastLeafBoundary(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	putN(t, db, "t1", 50, 50)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	cur := rtx.NewCursor(ns)

	require.NoError(t, cur.Seek(binary.BigEndian.AppendUint32(nil, 999)))
	assert.False(t, cur.Valid())
}

// =============================================================================
// Key/Value with overflow
// =============================================================================

func TestCursorKeyValueOverflow(t *testing.T) {
	db := tempDBWithPageSize(t, 1024)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	bigKey := bytes.Repeat([]byte("K"), 500)
	bigVal := bytes.Repeat([]byte("V"), 500)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	require.NoError(t, tx2.Put(ns, bigKey, bigVal))
	require.NoError(t, tx2.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ns2, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	cur := rtx.NewCursor(ns2)

	require.NoError(t, cur.First())
	require.True(t, cur.Valid())

	k, err := cur.Key()
	require.NoError(t, err)
	assert.Equal(t, bigKey, k)

	v, err := cur.Value()
	require.NoError(t, err)
	assert.Equal(t, bigVal, v)
}

// =============================================================================
