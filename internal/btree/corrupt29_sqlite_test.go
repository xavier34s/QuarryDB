/*
Ported from SQLite: corrupt2.test, corrupt3.test, corrupt4.test, corrupt6.test, corrupt7.test, corrupt9.test
Sources:

	test/corrupt2.test
	test/corrupt3.test
	test/corrupt4.test
	test/corrupt6.test
	test/corrupt7.test
	test/corrupt9.test

Test scenario:
Combined corruption tests from six SQLite test files:
  - corrupt3: Overflow chain corruption (self-loop, invalid page, zeroed pointer)
  - corrupt7: Cell pointer offset corruption (0xFF, 0x04 high bytes)
  - corrupt2: Header magic, page-size, page type flags, cell count, cross-tree sharing,
    free-block list, freelist count header
  - corrupt6: Payload size varint corruption (increased, decreased, oversized varints)
  - corrupt4: Negative freelist leaf count
  - corrupt9: Duplicate freelist entries

Deviations from original:
  - corrupt3: Overflow page offsets are computed dynamically by parsing our leaf cell
    format (varint(keyLen) | key | varint(valLen) | value_local | [overflow_ptr]).
    SQLite uses a different cell format with record headers.
  - corrupt2-1.2: Magic string is "BTree format 1\x00" (not SQLite's). Corrupt at offset 8.
  - corrupt2-1.3: Page size field at offsets 16-17, same as SQLite.
  - corrupt2-1.4, 1.5: Free-block list pointer at page 1 btree header (offset 101-102).
  - corrupt2-5.1: Cross-table page sharing adapted to two namespaces. Exact cell offsets
    are computed dynamically from ns.RootPage().
  - corrupt2-7.1a, 7.1b, 8.1: Index B-tree corruption adapted to table B-tree corruption.
    Our B-tree uses type 10 (leaf index) for leaf pages and type 2 (interior index) for
    interior pages. Original corrupted index leaf pages.
  - corrupt2-14.2/14.3: Freelist count corruption at offset 36, same as SQLite.
  - corrupt6: SerialTypeLen corruption adapted to payload varint corruption in our cell
    format. Our cells have varint(keyLen) + key + varint(valLen) + value instead of
    SQLite's record header format.
  - corrupt7: Cell pointer array offsets computed dynamically from the leaf page.
    Original used hardcoded offset 1062.
  - corrupt4-1.4: DROP TABLE adapted to delete operations that trigger freelist usage.
  - corrupt9: Setup adapted -- no CREATE INDEX. We insert/delete rows to create freelist
    pages. Freelist trunk page corruption is the same.
  - corrupt2-2.1, 3.1, 4.1, 6.1-6.4, 9.1, 10.1-10.2, 11.1, 12.1, 13.1-13.3:
    OUT_OF_SCOPE -- require auto_vacuum, CREATE INDEX, sqlite_master, writable_schema.
  - corrupt4-2.0 through 2.3: OUT_OF_SCOPE -- sqlite_master multi-level B-tree.
  - corrupt7-3.1: OUT_OF_SCOPE -- commented out in original.
  - corrupt6-1.2, 1.3, 1.5.1, 1.5.2: OUT_OF_SCOPE -- hexio_read format verification.
  - corrupt9-2.2, 3.2, 4.2: OUT_OF_SCOPE -- CREATE INDEX + REINDEX.
*/
package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --------------------------------------------------------------------------
// Setup helpers
// --------------------------------------------------------------------------

// setupCorrupt29DB creates a DB with page_size=1024, one namespace "t1" with
// a single large value (2000 bytes) that creates overflow pages. Checkpoints,
// closes, and returns path, clean template bytes, and the root page number.
func setupCorrupt29DB(t *testing.T) (string, []byte, uint32) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 1024})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// Insert a 2000-byte value to create overflow pages (like corrupt3 setup)
	bigVal := bytes.Repeat([]byte("0123456789"), 200) // 2000 bytes
	key := binary.BigEndian.AppendUint32(nil, uint32(1))
	require.NoError(t, tx.Put(ns, key, bigVal))
	rootPage := ns.RootPage()
	require.NoError(t, tx.Commit())

	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.IntegrityCheck())
	require.NoError(t, db.Close())

	template, err := os.ReadFile(path)
	require.NoError(t, err)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template, rootPage
}

// findOverflowPageInCell locates the overflow page pointer for the first cell
// on a leaf page. Returns the absolute offset of the overflow page pointer in
// the file data, and the overflow page number.
// Leaf cell format: varint(keyLen) | key | varint(valLen) | value_local | [4-byte overflow pgno]
func findOverflowPageInCell(t *testing.T, data []byte, pageStart, pageSize int) (ovflPtrAbsOff int, ovflPgno uint32) {
	t.Helper()
	hdrOff := pageStart
	// For page 1, account for the 100-byte DB header
	if pageStart == 0 {
		hdrOff = dbHeaderSize
	}

	pt := data[hdrOff]
	require.True(t, pt == pageTypeLeafIdx, "expected leaf index page (type %d), got %d", pageTypeLeafIdx, pt)

	cellCount := int(binary.BigEndian.Uint16(data[hdrOff+3 : hdrOff+5]))
	require.True(t, cellCount >= 1, "need at least 1 cell, got %d", cellCount)

	// First cell pointer is at hdrOff + 8 (leaf header is 8 bytes)
	cellOff := int(binary.BigEndian.Uint16(data[hdrOff+8 : hdrOff+10]))
	absOff := pageStart + cellOff

	// Parse cell (v5 format): varint(keyLen), varint(valLen), payload
	keyLen, kn := getVarint(data[absOff:])
	valLen, vn := getVarint(data[absOff+kn:])
	pos := absOff + kn + vn // after both varints

	// Compute local payload size (unified format)
	usable := pageSize
	totalPayload := int(keyLen) + int(valLen)
	nLocal := localPayloadSize(totalPayload, usable)
	ovflPtrAbsOff = pos + nLocal

	if ovflPtrAbsOff+4 > len(data) {
		t.Fatalf("overflow pointer offset %d extends past file (size=%d)", ovflPtrAbsOff, len(data))
	}

	ovflPgno = binary.BigEndian.Uint32(data[ovflPtrAbsOff : ovflPtrAbsOff+4])
	return ovflPtrAbsOff, ovflPgno
}

// --------------------------------------------------------------------------
// Group C: Overflow chain corruption (from corrupt3)
// --------------------------------------------------------------------------

// Port of corrupt3-1.1 + corrupt3-1.6 (lines 38-68 in corrupt3.test)
// Original: Creates a table with 2000-char text on 1024-byte pages, verifies
// file is 3 pages and integrity check passes.
func TestSqlite_Corrupt3_1_1_Setup(t *testing.T) {
	path, template, _ := setupCorrupt29DB(t)

	// Verify file is at least 2 pages (data + overflow)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.True(t, info.Size() >= 1024*2, "file should be at least 2 pages, got %d bytes", info.Size())
	t.Logf("file size = %d bytes (%d pages)", info.Size(), info.Size()/1024)
	_ = template
}

// Port of corrupt3-1.7 + corrupt3-1.8 (lines 72-85 in corrupt3.test)
// Original: Makes overflow chain loop back on itself by writing the overflow
// page's own page number into its "next overflow page" pointer (bytes 0-3 of
// overflow page). IntegrityCheck detects "2nd reference to page N".
func TestSqlite_Corrupt3_OverflowSelfLoop(t *testing.T) {
	path, template, rootPage := setupCorrupt29DB(t)
	pageSize := 1024

	data := make([]byte, len(template))
	copy(data, template)

	// Find the overflow page for the first cell
	rootStart := int(rootPage-1) * pageSize
	_, ovflPgno := findOverflowPageInCell(t, data, rootStart, pageSize)
	require.True(t, ovflPgno > 0, "expected an overflow page pointer, got 0")
	t.Logf("overflow page = %d", ovflPgno)

	// Corrupt: make the overflow page's "next page" pointer point to itself
	ovflBase := int(ovflPgno-1) * pageSize
	binary.BigEndian.PutUint32(data[ovflBase:ovflBase+4], ovflPgno)

	require.NoError(t, os.WriteFile(path, data, 0644))
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	// corrupt3-1.7: Attempt to read -- may or may not error
	db, err := testOpen(t, path, Options{PageSize: 1024})
	if err != nil {
		return
	}
	defer func() { _ = db.Close() }()

	// Read attempt -- must not panic
	panicked := catchPanicWithReadTx(db, func(rtx *ReadTx) {
		ns, err := db.getNamespaceLocked("t1")
		if err != nil {
			return
		}
		key := binary.BigEndian.AppendUint32(nil, uint32(1))
		_, _ = rtx.Get(ns, key)
	})
	assert.Nil(t, panicked, "should not panic on self-referencing overflow chain")

	// corrupt3-1.8: IntegrityCheck should detect the loop
	panicked, intErr := corruptAndCheckIntegrity(path, 1024)
	assert.Nil(t, panicked, "IntegrityCheck should not panic on overflow self-loop")
	assert.Error(t, intErr, "IntegrityCheck should detect overflow self-loop")
	if intErr != nil {
		t.Logf("integrity error: %v", intErr)
	}
}

// Port of corrupt3-1.9 + corrupt3-1.10 (lines 90-104 in corrupt3.test)
// Original: Changes the overflow pointer to point to a non-existent page (beyond
// the DB file). SELECT fails with malformed. IntegrityCheck reports invalid page.
func TestSqlite_Corrupt3_OverflowInvalidPage(t *testing.T) {
	path, template, rootPage := setupCorrupt29DB(t)
	pageSize := 1024

	data := make([]byte, len(template))
	copy(data, template)

	// Find the overflow page pointer in the cell
	rootStart := int(rootPage-1) * pageSize
	ovflPtrAbsOff, _ := findOverflowPageInCell(t, data, rootStart, pageSize)

	// Compute a page number beyond the file size
	totalPages := uint32(len(data) / pageSize)
	invalidPage := totalPages + 1

	// Corrupt: write the invalid page number as the overflow pointer
	binary.BigEndian.PutUint32(data[ovflPtrAbsOff:ovflPtrAbsOff+4], invalidPage)

	require.NoError(t, os.WriteFile(path, data, 0644))
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	// corrupt3-1.9: Read should fail
	db, err := testOpen(t, path, Options{PageSize: 1024})
	if err != nil {
		return
	}

	panicked := catchPanicWithReadTx(db, func(rtx *ReadTx) {
		ns, err := db.getNamespaceLocked("t1")
		if err != nil {
			return
		}
		key := binary.BigEndian.AppendUint32(nil, uint32(1))
		_, err = rtx.Get(ns, key)
		// Error is expected
	})
	assert.Nil(t, panicked, "should not panic on overflow pointing to non-existent page")
	_ = db.Close()

	// corrupt3-1.10: IntegrityCheck should report the invalid page
	panicked, intErr := corruptAndCheckIntegrity(path, 1024)
	assert.Nil(t, panicked, "IntegrityCheck should not panic on invalid overflow page")
	assert.Error(t, intErr, "IntegrityCheck should detect invalid overflow page number")
	if intErr != nil {
		t.Logf("integrity error: %v", intErr)
	}
}

// Port of corrupt3-1.11 + corrupt3-1.12 (lines 105-119 in corrupt3.test)
// Original: Changes the overflow pointer to 0 (truncating the overflow chain).
// SELECT fails. IntegrityCheck reports "overflow list length is 0 but should be N".
func TestSqlite_Corrupt3_OverflowZeroed(t *testing.T) {
	path, template, rootPage := setupCorrupt29DB(t)
	pageSize := 1024

	data := make([]byte, len(template))
	copy(data, template)

	// Find the overflow page pointer
	rootStart := int(rootPage-1) * pageSize
	ovflPtrAbsOff, _ := findOverflowPageInCell(t, data, rootStart, pageSize)

	// Corrupt: zero out the overflow pointer
	binary.BigEndian.PutUint32(data[ovflPtrAbsOff:ovflPtrAbsOff+4], 0)

	require.NoError(t, os.WriteFile(path, data, 0644))
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	// corrupt3-1.11: Read should fail
	db, err := testOpen(t, path, Options{PageSize: 1024})
	if err != nil {
		return
	}

	panicked := catchPanicWithReadTx(db, func(rtx *ReadTx) {
		ns, err := db.getNamespaceLocked("t1")
		if err != nil {
			return
		}
		key := binary.BigEndian.AppendUint32(nil, uint32(1))
		_, err = rtx.Get(ns, key)
		// Error is expected
	})
	assert.Nil(t, panicked, "should not panic on zeroed overflow pointer")
	_ = db.Close()

	// corrupt3-1.12: IntegrityCheck
	panicked, intErr := corruptAndCheckIntegrity(path, 1024)
	assert.Nil(t, panicked, "IntegrityCheck should not panic on zeroed overflow")
	assert.Error(t, intErr, "IntegrityCheck should detect truncated overflow chain")
	if intErr != nil {
		t.Logf("integrity error: %v", intErr)
	}
}

// --------------------------------------------------------------------------
// Group B: Cell pointer offset corruption (from corrupt7)
// --------------------------------------------------------------------------

// setupCorrupt7DB creates a DB with page_size=1024, namespace "t1" with 16
// small KV pairs. Returns path, template, root page.
func setupCorrupt7DB(t *testing.T) (string, []byte, uint32) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 1024})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// Insert 16 rows with small values (like corrupt7 original)
	for i := 1; i <= 16; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, []byte{byte(i)}))
	}
	rootPage := ns.RootPage()
	require.NoError(t, tx.Commit())

	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.IntegrityCheck())
	require.NoError(t, db.Close())

	template, err := os.ReadFile(path)
	require.NoError(t, err)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template, rootPage
}

// Port of corrupt7-1.1 + corrupt7-1.4 (lines 39-63 in corrupt7.test)
// Original: Creates table with 16 integer rows on 1024-byte pages, integrity check.
func TestSqlite_Corrupt7_1_1_Setup(t *testing.T) {
	path, _, _ := setupCorrupt7DB(t)

	info, err := os.Stat(path)
	require.NoError(t, err)
	t.Logf("file size = %d bytes (%d pages)", info.Size(), info.Size()/1024)
}

// Port of corrupt7-2.1 (lines 67-73 in corrupt7.test)
// Original: Corrupts byte at offset 1062 to 0xFF. This is the high byte of the
// last cell pointer in the cell array on page 2, making it point to ~0xFF?? which
// is way beyond the page. IntegrityCheck detects "Offset NNNNN out of range".
// DEVIATION: We compute the offset of the last cell pointer dynamically from
// the leaf page's cell count and header size.
func TestSqlite_Corrupt7_2_1(t *testing.T) {
	path, template, rootPage := setupCorrupt7DB(t)
	pageSize := 1024

	data := make([]byte, len(template))
	copy(data, template)

	// Find the leaf page. If root is an interior page, we need a child page.
	// For 16 small entries on 1024-byte pages, the root should be a leaf.
	rootStart := int(rootPage-1) * pageSize
	hdrOff := rootStart
	if rootPage == 1 {
		hdrOff += dbHeaderSize
	}
	pt := data[hdrOff]

	var leafStart, leafHdrOff int
	if pt == pageTypeLeafIdx {
		// Root is the leaf
		leafStart = rootStart
		leafHdrOff = hdrOff
	} else if pt == pageTypeIntIdx {
		// Root is interior -- get right child as leaf
		rightChild := binary.BigEndian.Uint32(data[hdrOff+8 : hdrOff+12])
		leafStart = int(rightChild-1) * pageSize
		leafHdrOff = leafStart
	} else {
		t.Fatalf("unexpected page type %d for root", pt)
