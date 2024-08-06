package btree

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// tempDBWithPageSize creates a temp DB with a custom page size and registers cleanup.
func tempDBWithPageSize(t *testing.T, pageSize uint32) *DB {
	t.Helper()
	resetPageBufferPool()
	dir := t.TempDir()
	db, err := Open(filepath.Join(dir, "test.db"), Options{PageSize: pageSize})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// testOpen resets the page buffer pool and opens a database. Use in tests that
// call Open directly instead of tempDBWithPageSize.
func testOpen(t testing.TB, path string, opts Options) (*DB, error) {
	t.Helper()
	resetPageBufferPool()
	return Open(path, opts)
}

// putN inserts rows 1..n with 4-byte big-endian keys and zero-filled values of valSize.
func putN(t *testing.T, db *DB, nsName string, n int, valSize int) {
	t.Helper()
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked(nsName)
	require.NoError(t, err)
	for i := 1; i <= n; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, valSize)))
	}
	require.NoError(t, tx.Commit())
}

// updateAll overwrites all n rows (keys 1..n) with a new value of valSize.
func updateAll(t *testing.T, db *DB, nsName string, n int, valSize int) {
	t.Helper()
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked(nsName)
	require.NoError(t, err)
	for i := 1; i <= n; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns, key, make([]byte, valSize)))
	}
