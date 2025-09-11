package btree

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDebugMVCC(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := testOpen(t, dbPath, Options{PageSize: 1024})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	// Create namespace and insert 5 rows
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	pairs := [][2]uint32{{1, 2}, {3, 4}, {5, 6}, {7, 8}, {9, 10}}
	for _, p := range pairs {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		require.NoError(t, tx.Put(ns, intKey(p[0]), intVal(p[1])))
		require.NoError(t, tx.Commit())
	}

	// Read current WAL state
	t.Logf("WAL nFrame after setup: %d", db.pager.wal.nFrame.Load())
	t.Logf("WAL index maxFrame: %d", db.pager.wal.index.maxFrame.Load())

	// Dump all page->frame mappings
	db.pager.wal.index.mu.RLock()
	for pgno, frame := range db.pager.wal.index.pageMap {
		t.Logf("  pageMap[%d] = frame %d", pgno, frame)
	}
	db.pager.wal.index.mu.RUnlock()

	// Open reader rtx2
	rtx2, err := db.BeginRead()
	require.NoError(t, err)
	t.Logf("Reader walMaxFrame: %d", rtx2.walMaxFrame)

	// Get namespace (uses pager.getPage which uses pager.walMaxFrame)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	t.Logf("Namespace t1 rootPage: %d", ns.rootPage)

	// Count using reader
