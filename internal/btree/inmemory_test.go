package btree

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInMemory_OpenClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	opts := DefaultOptions()
	opts.InMemory = true
	db, err := testOpen(t, path, opts)
	require.NoError(t, err)

	// Verify no files created on disk
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err), "database file should not exist for InMemory")
	_, err = os.Stat(path + "-wal")
	assert.True(t, os.IsNotExist(err), "WAL file should not exist for InMemory")
	_, err = os.Stat(path + "-wal-shm")
	assert.True(t, os.IsNotExist(err), "SHM file should not exist for InMemory")

	require.NoError(t, db.Close())
}

func TestInMemory_WriteAndRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	opts := DefaultOptions()
	opts.InMemory = true
	db, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer db.Close()

	// Create namespace and write data
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("key1"), []byte("value1")))
	require.NoError(t, tx.Put(ns, []byte("key2"), []byte("value2")))
	require.NoError(t, tx.Commit())

	// Read data back
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("test")
	require.NoError(t, err)
	val, err := rtx.Get(ns2, []byte("key1"))
	require.NoError(t, err)
	assert.Equal(t, []byte("value1"), val)
	val, err = rtx.Get(ns2, []byte("key2"))
	require.NoError(t, err)
	assert.Equal(t, []byte("value2"), val)
	require.NoError(t, rtx.Rollback())
}

func TestInMemory_Checkpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	opts := DefaultOptions()
	opts.InMemory = true
	opts.DisableAutoCheckpoint = true
	db, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer db.Close()

	// Write data
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("test")
	require.NoError(t, err)
	for i := range 100 {
		key := []byte("key-" + string(rune('A'+i%26)) + string(rune('0'+i/26)))
		require.NoError(t, tx.Put(ns, key, []byte("value")))
	}
	require.NoError(t, tx.Commit())

	// Manual checkpoint should succeed (moves frames to pcache)
	require.NoError(t, db.Checkpoint(CheckpointFull))

	// Data should still be readable after checkpoint
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("test")
	require.NoError(t, err)
	count, err := rtx.Count(ns2)
	require.NoError(t, err)
	assert.Equal(t, 100, count)
	require.NoError(t, rtx.Rollback())

	// No files on disk
	_, err = os.Stat(path)
	assert.True(t, os.IsNotExist(err))
}
