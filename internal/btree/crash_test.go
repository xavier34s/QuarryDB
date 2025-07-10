package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openDBNoCleanup opens a DB without registering a cleanup handler,
// so tests can manually control close/reopen behavior.
func openDBNoCleanup(t *testing.T, path string) *DB {
	t.Helper()
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	return db
}

// rawClose closes the DB without checkpointing by closing the underlying files directly.
// This simulates a crash where dirty pages are in the WAL but not checkpointed.
func rawClose(db *DB) {
	db.closing.Store(true)
	db.closed.Store(true)
	if db.pager.wal != nil {
		if db.pager.wal.index != nil {
			_ = db.pager.wal.index.close(false)
		}
		if db.pager.wal.file != nil {
			_ = db.pager.wal.file.Close()
			db.pager.wal.file = nil
		}
	}
	db.pager.writerCache.clear()
	if db.pager.file != nil {
		_ = db.pager.file.Close()
		db.pager.file = nil
	}
	// Remove from open registry so the path can be re-opened, and leave the
	// pager holding no key.
	if db.pager.registryKey != "" {
		openDBs.CompareAndDelete(db.pager.registryKey, db.pager)
		db.pager.registryKey = ""
	}
}

// TestCrash1_PartialWALFrame: Truncate WAL mid-frame. Only committed data visible.
func TestCrash1_PartialWALFrame(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	walPath := path + "-wal"

	// Write first commit
	db := openDBNoCleanup(t, path)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("key1"), []byte("val1")))
	require.NoError(t, tx.Commit())

	// Write second commit
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx2.Put(ns2, []byte("key2"), []byte("val2")))
	require.NoError(t, tx2.Commit())

	rawClose(db)

	// Truncate WAL mid-frame (cut into the second commit's frame)
	info, err := os.Stat(walPath)
	require.NoError(t, err)
	frameSize := int64(walFrameSize + DefaultPageSize)
	// Cut at halfway through the last frame
	truncAt := info.Size() - frameSize/2
	require.NoError(t, os.Truncate(walPath, truncAt))

	// Reopen — should recover first commit only
	db2 := openDBNoCleanup(t, path)
	defer func() { _ = db2.Close() }()

	rtx, err := db2.BeginRead()
	require.NoError(t, err)
	ns3, err := db2.getNamespaceLocked("data")
	require.NoError(t, err)
	// key1 should be recoverable since it was in an earlier commit
	val, err := rtx.Get(ns3, []byte("key1"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val1"), val)
	require.NoError(t, rtx.Rollback())
}

// TestCrash2_CommitWithoutCheckpoint: Skip checkpoint on close. WAL replayed, data intact.
func TestCrash2_CommitWithoutCheckpoint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db := openDBNoCleanup(t, path)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k1"), []byte("v1")))
	require.NoError(t, tx.Put(ns, []byte("k2"), []byte("v2")))
	require.NoError(t, tx.Commit())

	// Close without checkpoint (simulates crash after commit)
	rawClose(db)

	// Reopen — WAL should be replayed
	db2 := openDBNoCleanup(t, path)
	defer func() { _ = db2.Close() }()

	rtx, err := db2.BeginRead()
	require.NoError(t, err)
	ns2, err := db2.getNamespaceLocked("data")
	require.NoError(t, err)
	v1, err := rtx.Get(ns2, []byte("k1"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v1"), v1)
	v2, err := rtx.Get(ns2, []byte("k2"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v2"), v2)
	require.NoError(t, rtx.Rollback())
}

// TestCrash3_PartialCheckpoint: Write some frames to DB, don't truncate WAL.
// WAL replayed (idempotent).
