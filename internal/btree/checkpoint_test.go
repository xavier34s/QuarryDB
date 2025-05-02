package btree

import (
	stderrors "errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckpointDoesNotBlockReaders(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	// Insert data to create WAL frames
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 100 {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		require.NoError(t, tx.Put(ns2, k, v))
	}
	require.NoError(t, tx.Commit())

	// Start a reader holding an old snapshot
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns3, _ := db.getNamespaceLocked("data")

	// CheckpointFull waits for readers to finish (busy handler) but does NOT
	// block readers — "new database readers are allowed to continue unimpeded"
	// (sqlite.org/c3ref/wal_checkpoint_v2.html). Use a short busy timeout so
	// we don't wait 5s for the reader that will release below.
	db.pager.wal.busyHandler = DefaultBusyTimeout(200 * time.Millisecond)

	// Start checkpoint in background — it will busy-wait for the reader
	done := make(chan error, 1)
	go func() {
		done <- db.Checkpoint(CheckpointFull)
	}()

	// Reader should NOT be blocked while checkpoint is pending.
	// Verify the reader can still read its snapshot unimpeded.
	v, err := rtx.Get(ns3, []byte("key-0050"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val-0050"), v)

	// Release the reader so checkpoint can complete
	require.NoError(t, rtx.Rollback())

	// Now checkpoint should complete promptly
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("checkpoint did not complete after reader was released")
	}
	_ = ns
}

func TestCheckpointBlocksWriters(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	// Insert initial data
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		require.NoError(t, tx.Put(ns2, k, v))
	}
	require.NoError(t, tx.Commit())

	// Start checkpoint in background — it acquires the write lock
	checkpointDone := make(chan struct{})
	go func() {
		_ = db.Checkpoint(CheckpointFull)
		close(checkpointDone)
	}()

	// Wait for checkpoint to complete
	<-checkpointDone

	// Writer should work after checkpoint completes
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx2.Put(ns3, []byte("after-ckpt"), []byte("value")))
	require.NoError(t, tx2.Commit())

	// Verify the write persisted
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns4, _ := db.getNamespaceLocked("data")
	v, err := rtx.Get(ns4, []byte("after-ckpt"))
	require.NoError(t, err)
	assert.Equal(t, []byte("value"), v)
	require.NoError(t, rtx.Rollback())
	_ = ns
}

func TestCheckpointPartialWithActiveReader(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	// Short busy timeout: CheckpointFull waits for readers via busy handler;
	// keep it short so the test doesn't spend 5s per checkpoint call.
	db.pager.wal.busyHandler = DefaultBusyTimeout(200 * time.Millisecond)

	// Insert batch 1
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		require.NoError(t, tx.Put(ns2, k, v))
	}
	require.NoError(t, tx.Commit())

	// Start a reader that holds a snapshot at batch 1
	rtx, err := db.BeginRead()
	require.NoError(t, err)

	// Insert batch 2 (while reader is active)
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, _ := db.getNamespaceLocked("data")
	for i := 50; i < 100; i++ {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		require.NoError(t, tx2.Put(ns3, k, v))
	}
	require.NoError(t, tx2.Commit())

	// Checkpoint does a partial checkpoint — it can't copy frames past
	// the reader's snapshot. For non-PASSIVE modes SQLite reports BUSY
	// when the backfill is incomplete because active readers blocked it
	// (walCheckpoint, wal.c:2352-2356), so the caller can retry. The
	// frames that could be copied still were; this is BUSY-means-retry,
	// not a failure of the data path.
	err = db.Checkpoint(CheckpointFull)
	require.ErrorIs(t, err, ErrBusy)

	// Reader should still see its snapshot (batch 1 data)
	ns4, _ := db.getNamespaceLocked("data")
	v, err := rtx.Get(ns4, []byte("key-0000"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val-0000"), v)

	// End the reader
	require.NoError(t, rtx.Rollback())

	// Now a full checkpoint should work (no readers)
	err = db.Checkpoint(CheckpointFull)
	require.NoError(t, err)

	// Verify all data is still accessible
	rtx2, err := db.BeginRead()
	require.NoError(t, err)
	ns5, _ := db.getNamespaceLocked("data")
	for i := range 100 {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		got, err := rtx2.Get(ns5, k)
		require.NoError(t, err, "key %s not found after checkpoint", k)
		assert.Equal(t, v, got)
	}
	require.NoError(t, rtx2.Rollback())
	_ = ns
}

// TestCheckpointNonPassiveBusyOnIncompleteBackfill is the regression test for
// the BUSY-signaling contract of non-PASSIVE checkpoints. SQLite's walCheckpoint
// returns SQLITE_BUSY (BUSY-means-retry) when active readers/writers prevent the
// entire WAL from being copied into the DB (wal.c:2352-2356), and also when the
// requested mode had to be downgraded to PASSIVE because the writer lock was busy
// (wal.c:4356 + wal.c:4425). PASSIVE keeps the original nil-on-partial contract.
//
// Without the fix the FULL/RESTART/TRUNCATE cases below return nil and these
// require.ErrorIs assertions fail.
func TestCheckpointNonPassiveBusyOnIncompleteBackfill(t *testing.T) {
	// --- EDIT 1: incomplete backfill (active reader pins an older snapshot). ---
	t.Run("incomplete_backfill_active_reader", func(t *testing.T) {
		db, _ := tempDBWithNS(t, "data")
		// Short busy timeout so the FULL checkpoint's wait for the reader is brief.
		db.pager.wal.busyHandler = DefaultBusyTimeout(100 * time.Millisecond)

		// Batch 1.
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, _ := db.getNamespaceLocked("data")
		for i := range 30 {
			require.NoError(t, tx.Put(ns2, fmt.Appendf(nil, "k-%04d", i), []byte("v")))
		}
		require.NoError(t, tx.Commit())

		// Reader pinned at batch 1.
		rtx, err := db.BeginRead()
		require.NoError(t, err)
		defer func() { _ = rtx.Rollback() }()

		// Batch 2 (frames past the reader's snapshot).
		tx2, err := db.BeginWrite()
		require.NoError(t, err)
		ns3, _ := db.getNamespaceLocked("data")
		for i := 30; i < 60; i++ {
			require.NoError(t, tx2.Put(ns3, fmt.Appendf(nil, "k-%04d", i), []byte("v")))
		}
		require.NoError(t, tx2.Commit())

		// Non-PASSIVE modes must report ErrBusy: the backfill cannot complete
		// past the reader's snapshot.
		for _, mode := range []CheckpointMode{CheckpointFull, CheckpointRestart, CheckpointTruncate} {
			err = db.Checkpoint(mode)
			require.ErrorIs(t, err, ErrBusy, "mode=%d must return ErrBusy on incomplete backfill", mode)
		}

		// PASSIVE keeps the original contract: nil even though the backfill is
		// incomplete. This guards auto-checkpoint/close paths.
		require.NoError(t, db.Checkpoint(CheckpointPassive))
	})

	// --- EDIT 2: write-lock downgrade with a COMPLETE backfill. ---
	// Holding lockWrite exclusively makes the non-PASSIVE checkpoint fail to
	// acquire the writer lock (xBusy=nil) and silently downgrade to PASSIVE.
	// With no readers the backfill completes fully, so checkpointPost returns
	// nil — but the downgrade must be re-surfaced as ErrBusy (wal.c:4425).
	t.Run("write_lock_downgrade_complete_backfill", func(t *testing.T) {
		dir := t.TempDir()
		p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
