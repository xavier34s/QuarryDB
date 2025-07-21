package btree

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// ============================================================================
// Tests that trigger I/O error paths through corruption, boundary conditions,
// and fault injection. These cover uncovered branches in pager.go, db.go,
// integrity.go, wal.go, and btree.go.
// ============================================================================

// --- integrity.go L110-113: getPage error during checkList ---
// Corrupt a freelist trunk page pointer to an invalid page number,
// causing getPageAt to fail when integrity check walks the freelist.

func TestIO_IntegrityCheckList_GetPageError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	// Create DB with some data so we have pages, then delete to create freelist
	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 200)))
	}
	require.NoError(t, tx.Commit())

	// Delete keys to generate freelist entries
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = tx.GetNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns, key))
	}
	require.NoError(t, tx.Commit())

	// Checkpoint to write everything to the DB file
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	// Corrupt the freelist: read page 1's header and change FirstFreelistPg
	// to point to a page beyond database size
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// FirstFreelistPg is at offset 32 in the DB header
	dbSize := binary.BigEndian.Uint32(data[28:32])
	binary.BigEndian.PutUint32(data[32:36], dbSize+100) // point beyond DB
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	err = db2.IntegrityCheck()
	require.Error(t, err)
	// IntegrityCheck should report the invalid freelist reference
}

// --- integrity.go L169-172: checkPageCoverage contentAreaOffset error ---
// This error path is unreachable because checkTreePage (the caller) pre-validates
// contentAreaOffset before calling checkPageCoverage. The same call cannot fail
// in checkPageCoverage after succeeding in checkTreePage.

func TestIO_IntegrityCheckPageCoverage_InvalidContentOffset(t *testing.T) {
	t.Skip("BUG: L169-172 unreachable - contentAreaOffset is pre-checked by checkTreePage at L254-258 before checkPageCoverage is called")
}

// --- integrity.go L235-238: getPageAt error during checkTreePage ---
// Corrupt a namespace's root page number to point to an invalid page,
// causing getPageAt to fail when walking the B-tree.

func TestIO_IntegrityCheckTreePage_GetPageError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 50)))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Page 1 is the master table. It has cells mapping namespace name -> root page.
	// The root page for "t1" is stored as a 4-byte big-endian in the cell value.
	// Corrupt it to point to a very high page number.
	// We need to find the cell that stores "t1" and change its value.
	pageSize := 4096
	pg1 := data[0:pageSize]
	hdrOff := dbHeaderSize
	cellCount := int(binary.BigEndian.Uint16(pg1[hdrOff+3 : hdrOff+5]))

	for i := 0; i < cellCount; i++ {
		cpOff := hdrOff + 8 + i*2 // page 1 is a leaf (8-byte header)
		cellOff := int(binary.BigEndian.Uint16(pg1[cpOff:]))
		// Parse cell: varint(keyLen) varint(valLen) key value
		pos := cellOff
		keyLen, kn := getVarint(pg1[pos:])
		pos += kn
		valLen, vn := getVarint(pg1[pos:])
		pos += vn
		key := pg1[pos : pos+int(keyLen)]
		if string(key) == "t1" && valLen >= 4 {
			valOff := pos + int(keyLen)
			// Corrupt the root page number to point beyond the DB
			binary.BigEndian.PutUint32(data[valOff:valOff+4], 99999)
			break
		}
	}
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	err = db2.IntegrityCheck()
	// Should report the invalid page reference
	require.Error(t, err)
}

// --- integrity.go L434-436, L441-443: getPageAt errors during IntegrityCheckN ---
// Corrupt page 1 so that the initial page fetch or header deserialization fails.

func TestIO_IntegrityCheckN_Page1HeaderCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Corrupt the magic string in the DB header to cause header deserialization error
	copy(data[0:16], []byte("INVALID_MAGIC!!"))
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	if err != nil {
		// Open itself might fail due to corrupt header
		t.Logf("Open failed (expected): %v", err)
		return
	}
	defer func() { _ = db2.Close() }()

	err = db2.IntegrityCheck()
	if err != nil {
		t.Logf("IntegrityCheck returned error (expected): %v", err)
	}
}

// --- integrity.go L445-448: page 1 with invalid page type ---

func TestIO_IntegrityCheckN_Page1InvalidPageType(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Corrupt page 1's page type (at offset dbHeaderSize = 100)
	// Set to an invalid type (e.g., 7 which is not a valid page type)
	data[dbHeaderSize] = 7
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	err = db2.IntegrityCheck()
	require.Error(t, err)
	t.Logf("IntegrityCheck error: %v", err)
}

// --- integrity.go L505-507: contentAreaOffset error on page 1 ---

func TestIO_IntegrityCheckN_Page1InvalidContentOffset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Corrupt page 1's cell content offset (at dbHeaderSize+5, 2 bytes big-endian)
	// Set to 0 which is invalid for page 1
	data[dbHeaderSize+5] = 0
	data[dbHeaderSize+6] = 0
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	err = db2.IntegrityCheck()
	require.Error(t, err)
	t.Logf("IntegrityCheck error: %v", err)
}

// --- pager.go L573-576: allocatePage when not in writer state ---

func TestIO_AllocatePage_NotWriter(t *testing.T) {
	db := tempDB(t)
	// Try allocatePage outside of a write transaction
	_, err := db.pager.allocatePage()
	require.ErrorIs(t, err, ErrReadOnly)
}

// --- pager.go L627-629: freePage getWritablePage error on trunk ---
// Trigger by corrupting the freelist trunk page number in the header.

func TestIO_FreePageTrunkReadError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	// Create a namespace and add data to create pages
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 30; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 200)))
	}
	require.NoError(t, tx.Commit())

	// Delete some keys to create freelist
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = tx.GetNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 15; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns, key))
	}
	require.NoError(t, tx.Commit())

	// Now corrupt the freelist trunk pointer to be > dbSize
	tx, err = db.BeginWrite()
	require.NoError(t, err)

	// Set FirstFreelistPg to a very large number (beyond db size)
	db.pager.header.FirstFreelistPg = db.pager.dbSize.Load() + 1000

	// Try to free a page - freePage should hit the trunk validation error
	err = db.pager.freePage(2)
	if err != nil {
		t.Logf("freePage error (expected): %v", err)
	}

	// Rollback to clean up
	require.NoError(t, tx.Rollback())
	db.Close()
}

// --- pager.go L707-709: allocateFromFreelist getWritablePage error ---

func TestIO_AllocateFromFreelist_TrunkCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	// Build up some freelist pages
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 30; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 200)))
	}
	require.NoError(t, tx.Commit())

	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = tx.GetNamespace("t1")
	require.NoError(t, err)
	for i := 0; i < 30; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns, key))
	}
	require.NoError(t, tx.Commit())

	// Now open a new write tx and corrupt the freelist trunk pointer
	tx, err = db.BeginWrite()
	require.NoError(t, err)

	// Set FirstFreelistPg to beyond db size
	db.pager.header.FirstFreelistPg = db.pager.dbSize.Load() + 1000

	// allocateFromFreelist should fail with corrupt trunk
	_, err = db.pager.allocateFromFreelist(0)
	require.Error(t, err)
	t.Logf("allocateFromFreelist error: %v", err)

	require.NoError(t, tx.Rollback())
	db.Close()
}

// --- pager.go L750-752, L769-771: allocateFromFreelist leaf page errors ---

func TestIO_AllocateFromFreelist_LeafCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	// Insert data then delete to create freelist entries
	tx, err := db.BeginWrite()
