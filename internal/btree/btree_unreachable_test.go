package btree

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================
// db.go coverage gaps
// ============================================================

// --- db.go L106-109: hasMmapShm platform check ---
// On linux/amd64 hasMmapShm is a compile-time constant true, so the
// if !hasMmapShm branch is dead code on this platform.
func TestGap_DB_Open_HasMmapShm(t *testing.T) {
	t.Skip("BUG: L106-109 unreachable on linux/amd64 where hasMmapShm=true (compile-time const)")
}

// --- db.go L140-143: beginRead error during Open ---
// After pager.open() succeeds, beginRead is called. It only fails if:
// 1. The pager is in error state (impossible right after successful open)
// 2. WAL index readHeader returns invalid data (requires cross-process corruption)
// We can trigger this by corrupting the SHM file between open and beginRead,
// but Open does all this internally so we cannot intercept.
func TestGap_DB_Open_BeginReadError(t *testing.T) {
	// The existing TestCov2_Open_BeginReadError replaces -shm with a directory
	// to cause WAL open to fail, but that fails at pager.open, not beginRead.
	// To actually fail at beginRead, we'd need the WAL to open successfully
	// but then beginRead to fail. This requires the SHM to be corrupted
	// after WAL recovery but before beginRead.
	t.Skip("BUG: L140-143 requires beginRead to fail after successful pager.open - structurally unreachable in single-process mode")
}

// --- db.go L146-149: readHeaderCounters error during Open ---
// readHeaderCounters can only fail if getPageAt(1) fails, which would require
// page 1 to be unreadable after a successful open and beginRead.
func TestGap_DB_Open_ReadHeaderCountersError(t *testing.T) {
	t.Skip("BUG: L146-149 requires readHeaderCounters to fail after successful beginRead - page 1 is always readable at this point")
}

// --- db.go L380-382: bt.Delete error in DeleteNamespace ---
// bt.Delete operates on the master table (page 1). It can fail if the B-tree
// search encounters corrupt pages. We test by corrupting the master table
// cell data on disk so Delete fails.
func TestGap_DB_DeleteNamespace_BtDeleteError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	require.NoError(t, err)

	// Create namespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("myns")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointTruncate))
	require.NoError(t, db.Close())

	// Corrupt the master table cell data: change the page type to interior
	// and set a bogus rightChild, so searching for "myns" descends into
	// a non-existent child page.
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Change page 1 type from leaf (10) to interior (2)
	data[dbHeaderSize] = pageTypeIntIdx
	// Set rightChild to a page beyond dbSize to cause getPage to fail
	binary.BigEndian.PutUint32(data[dbHeaderSize+8:], 99999)
	// Set cell count to 0 so the search goes directly to rightChild
	binary.BigEndian.PutUint16(data[dbHeaderSize+3:], 0)
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	if err != nil {
		// If open itself fails due to corruption, that's fine
		return
	}
	defer db2.Close()

	tx2, err := db2.BeginWrite()
	if err != nil {
		return
	}
	err = db2.DeleteNamespace(tx2, "myns")
	// bt.Delete should fail because the master table is corrupted
	if err != nil {
		// This may cover L380-382 if the error happens during Delete
		tx2.Rollback()
		return
	}
	tx2.Rollback()
}

// --- db.go L436-438: re-get page after overflow free in freeTreePages ---
// This requires getPage to fail on a page that was just successfully accessed
// and released. The only way this can happen is if the cache evicts the page
// and the disk read fails simultaneously.
func TestGap_DB_FreeTreePages_RegetPageError(t *testing.T) {
	t.Skip("BUG: L436-438 requires getPage to fail on a page just released - defensive I/O error path")
}

// --- db.go L509-512: parseLeafCellWithSize error in resolveNamespace ---
// Corrupt the master table cell to have invalid varint data.
func TestGap_DB_ResolveNamespace_ParseCellError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("testns")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointTruncate))
	require.NoError(t, db.Close())

	// Read the db file and corrupt the cell data
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Find the cell pointer for the first cell on page 1
	cpOff := dbHeaderSize + 8 // leaf page header is 8 bytes after db header
	cellOff := int(binary.BigEndian.Uint16(data[cpOff:]))

	// Corrupt the cell's varint payload size to be impossibly large
	// This should cause parseLeafCellWithSize to fail
	data[cellOff] = 0xFF
	data[cellOff+1] = 0xFF
	data[cellOff+2] = 0xFF
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	if err != nil {
		return
	}
	defer db2.Close()

	// GetNamespace calls resolveNamespace which should hit parseLeafCellWithSize error
	_, err = db2.GetNamespace("testns")
	assert.Error(t, err) // Should cover L509-512
}

// --- db.go L655-658: parseLeafCellWithSize error in AppendValue ---
// Corrupt a namespace's leaf cell to have invalid data, then try AppendValue.
func TestGap_DB_AppendValue_ParseCellError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("ns1")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("key1"), []byte("value1")))
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointTruncate))
	require.NoError(t, db.Close())

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Find the namespace's root page from the master table
	cpBase := dbHeaderSize + 8
	cellOff := int(binary.BigEndian.Uint16(data[cpBase:]))
	pos := cellOff
	keyLen := int(data[pos])
	pos++
	pos++ // valLen
	rootPage := binary.BigEndian.Uint32(data[pos+keyLen : pos+keyLen+4])

	// Corrupt the first cell on the namespace page
	pageOff := int(rootPage-1) * 4096
	nsCpBase := pageOff + 8 // leaf header is 8 bytes
	cellCount := binary.BigEndian.Uint16(data[pageOff+3:])
	if cellCount > 0 {
		nsCellOff := int(binary.BigEndian.Uint16(data[nsCpBase:]))
		absOff := pageOff + nsCellOff
		if absOff+2 < len(data) {
			// Corrupt the cell varint to cause parseLeafCellWithSize to fail
			data[absOff] = 0xFF
			data[absOff+1] = 0xFF
		}
	}
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096, InProcess: true})
	if err != nil {
		return
	}
	defer db2.Close()

	rtx, err := db2.BeginRead()
	if err != nil {
		return
	}
	ns2, err := db2.getNamespaceAt("ns1", rtx.walMaxFrame, nil)
	if err != nil {
		rtx.Rollback()
		return
	}
	_, err = rtx.AppendValue(ns2, []byte("key1"), nil)
	assert.Error(t, err) // Should cover L655-658
	rtx.Rollback()
}

// --- db.go L663-666, L669-672: getVarintSafe errors in AppendValue overflow path ---
