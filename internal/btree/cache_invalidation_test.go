package btree

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allowDoubleOpen removes a path from the open registry so a second Open()
// can succeed. Used only in multi-process simulation tests. It must use the
// same key derivation as Open (file identity, falling back to lexical path).
func allowDoubleOpen(path string) {
	key, err := openRegistryKey(path)
	if err != nil {
		return
	}
	openDBs.Delete(key)
}

// TestCacheInvalidation_SingleProcess_NotStaleAfterOwnWrite verifies that
// after a process writes and commits with MarkDataChanged, its next
// transaction does NOT report staleness (same-process avoidance).
func TestCacheInvalidation_SingleProcess_NotStaleAfterOwnWrite(t *testing.T) {
	db := tempDB(t)

	// Write some data with MarkDataChanged
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := wtx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, wtx.Put(ns, []byte("key1"), []byte("val1")))
	wtx.MarkDataChanged()
	require.NoError(t, wtx.Commit())

	// Next read transaction should NOT be stale
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx.IsDataStale(), "should not be stale after own write")
	assert.False(t, rtx.IsSchemaStale(), "schema should not be stale")
	require.NoError(t, rtx.Rollback())
}

// TestCacheInvalidation_MultiProcess_DetectsExternalWrite verifies that
// when two DB handles share the same file, writes from one are detected
// as stale by the other.
func TestCacheInvalidation_MultiProcess_DetectsExternalWrite(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	// Open first DB handle
	db1, err := testOpen(t, dbPath, Options{PageSize: 4096})
	require.NoError(t, err)
	defer db1.Close()

	// Open second DB handle (simulates another process)
	allowDoubleOpen(dbPath)
	db2, err := testOpen(t, dbPath, Options{PageSize: 4096})
	require.NoError(t, err)
	defer db2.Close()

	// Both should start clean (not stale)
	rtx1, err := db1.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx1.IsDataStale())
	assert.False(t, rtx1.IsSchemaStale())
	require.NoError(t, rtx1.Rollback())

	rtx2, err := db2.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx2.IsDataStale())
	assert.False(t, rtx2.IsSchemaStale())
	require.NoError(t, rtx2.Rollback())

	// DB1 writes data
	wtx, err := db1.BeginWrite()
	require.NoError(t, err)
	ns, err := wtx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, wtx.Put(ns, []byte("key1"), []byte("val1")))
	wtx.MarkDataChanged()
	require.NoError(t, wtx.Commit())

	// DB1 should NOT be stale (own write)
	rtx1, err = db1.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx1.IsDataStale(), "db1 should not be stale after own write")
	require.NoError(t, rtx1.Rollback())

	// DB2 should detect staleness (external write)
	rtx2, err = db2.BeginRead()
	require.NoError(t, err)
	assert.True(t, rtx2.IsDataStale(), "db2 should be stale after db1's write")
	require.NoError(t, rtx2.Rollback())
}

// TestCacheInvalidation_SchemaCookie verifies that MarkSchemaChanged
// increments the schema cookie and is detected by other handles.
func TestCacheInvalidation_SchemaCookie(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	db1, err := testOpen(t, dbPath, Options{PageSize: 4096})
	require.NoError(t, err)
	defer db1.Close()

	allowDoubleOpen(dbPath)
	db2, err := testOpen(t, dbPath, Options{PageSize: 4096})
	require.NoError(t, err)
	defer db2.Close()

	// DB1 makes a schema change
	wtx, err := db1.BeginWrite()
	require.NoError(t, err)
	_, err = wtx.CreateNamespace("newcollection")
	require.NoError(t, err)
	wtx.MarkSchemaChanged()
	wtx.MarkDataChanged()
	require.NoError(t, wtx.Commit())

	// DB2 should detect schema staleness
