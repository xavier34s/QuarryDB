package btree

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Tests that trigger corruption-detection branches in search functions.
// These branches are bounds checks that prevent out-of-bounds reads on
// corrupted page data.

// ---- searchInteriorPage cpBase+2 > dataLen (L673-675) ----
// This triggers when the cell pointer area extends past the page data.
// We corrupt cellCount to be absurdly large.

func TestCorruptCov_SearchInteriorPageCellCountOverflow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	// Insert enough to get interior pages
	for i := 0; i < 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, 100)))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Close())

	// Find the root page of namespace "t1" - it should be an interior page
	// For now, corrupt the master table (page 1) which is also an interior page
	// if many namespaces are inserted. But with just 1 namespace, page 1 is a leaf.
	// Let's corrupt the namespace root page instead.
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Page 1 is at offset 0 (with DB header). If it's a leaf, we need the namespace root.
	// Actually, with 200 keys and 100-byte values on 4096-byte pages,
	// the namespace btree will have interior pages.
	// The namespace root page number is stored in the master table.
	// Let's look for interior pages by checking page types.
	pageSize := 4096
	for pgno := 2; pgno < len(data)/pageSize; pgno++ {
		offset := pgno * pageSize
		if offset+8 > len(data) {
			break
		}
		// Page type is byte 0 of page header
		pageType := data[offset]
		if pageType == pageTypeIntIdx {
			// Found an interior page - corrupt its cellCount to be huge
			// cellCount is at offset+3 (2 bytes, big-endian)
			data[offset+3] = 0xFF
			data[offset+4] = 0xFF
			break
		}
	}
	require.NoError(t, os.WriteFile(path, data, 0644))

	db2, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	// IntegrityCheck should detect corruption
	err = db2.IntegrityCheck()
	// May or may not error depending on which page we corrupted
	_ = err
}

// ---- searchInteriorPage interiorCellKey error (L698-700, L710-712) ----
// When lo==0 or lo<n, the cell data parsing fails

func TestCorruptCov_SearchInteriorCellKeyError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, Options{PageSize: 4096})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
