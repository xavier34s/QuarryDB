package btree

// Coverage for the WAL read-error propagation contract (docs/btree/NOTES.md
// drift-6, RESOLVED): once the wal-index resolves a frame for a page, a
// readFrame/readFrameRaw failure must surface as the page-get error at every
// getter — getPageWriter, readTempPage, getPageReader, readRawPage — matching
// C readDbPage (pager.c:3035-3046, sqlitec 3.52.0). See
// TestWALReadFrameErrorPropagates (wal_test.go) for the getPageReader cached
// path and the structural argument for why a failure is never a benign
// WAL-reset race.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// seedWALResolvedPage commits enough rows that several pages have live WAL
// frames, then returns a (pgno, frame) pair resolvable within maxFrame.
// DisableAutoCheckpoint on the DB keeps the frames in the WAL.
func seedWALResolvedPage(t *testing.T, db *DB, maxFrame uint32) (pgno, frame uint32) {
	t.Helper()
	for p := uint32(1); p <= db.pager.dbSize.Load(); p++ {
		if f := mustWiGet(t, db.pager.wal.index, p, maxFrame); f > 0 {
			return p, f
		}
	}
	t.Fatal("expected at least one page resolvable to a WAL frame")
	return 0, 0
}

func commitRows(t *testing.T, db *DB, ns string, n, valSize int) {
	t.Helper()
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	nsh, err := wtx.CreateNamespace(ns)
	require.NoError(t, err)
	for i := 1; i <= n; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, wtx.Put(nsh, key, make([]byte, valSize)))
	}
	require.NoError(t, wtx.Commit())
}

// TestWALReadFrameErrorPropagates_Writer pins propagation on the writer path
// (getPageWriter): the write lock excludes a concurrent restart, so a
// readFrame failure there is always genuine and must abort the page get. The
// faulted page must be discarded from the writer cache (no poisoned entry) so
// a retry after the fault clears re-reads successfully.
func TestWALReadFrameErrorPropagates_Writer(t *testing.T) {
	t.Cleanup(func() { setWalReadFrameFaultHook(nil) })

	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "test.db"), Options{PageSize: 4096, DisableAutoCheckpoint: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	commitRows(t, db, "t1", 64, 200)

	pager := db.pager
	nf := pager.wal.nFrame.Load()
	require.Greater(t, nf, uint32(0))
	targetPgno, targetFrame := seedWALResolvedPage(t, db, nf)

	// Hold the write lock (open write tx) — the getPageWriter context.
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	t.Cleanup(func() { _ = wtx.Rollback() })

	// Force a cache miss so getPage takes the WAL-read path.
	pager.writerCache.discard(targetPgno)

	sentinel := errors.New("injected WAL readFrame fault (writer)")
	var hookFired bool
	setWalReadFrameFaultHook(func(frame uint32) error {
		if frame == targetFrame {
			hookFired = true
			return sentinel
		}
		return nil
	})

	_, err = pager.getPage(targetPgno)
	require.True(t, hookFired, "fault hook must fire for the target frame")
	require.ErrorIs(t, err, sentinel, "writer-path readFrame failure must propagate")
	require.Contains(t, err.Error(), "WAL frame")
	require.Nil(t, pager.writerCache.fetch(targetPgno),
		"faulted page must be discarded from the writer cache, not poisoned")

	// Clearing the fault restores the read — the discarded slot re-reads.
	setWalReadFrameFaultHook(nil)
	pg, err := pager.getPage(targetPgno)
	require.NoError(t, err, "retry after the fault clears must succeed")
	require.NotNil(t, pg)
	pager.releasePage(pg)
}

// TestWALReadFrameErrorPropagates_TempPage pins propagation on the uncached
// reader path (readTempPage via getPageReader's nil-cache branch).
func TestWALReadFrameErrorPropagates_TempPage(t *testing.T) {
	t.Cleanup(func() { setWalReadFrameFaultHook(nil) })

	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "test.db"), Options{PageSize: 4096, DisableAutoCheckpoint: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	commitRows(t, db, "t1", 64, 200)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	t.Cleanup(func() { _ = rtx.Rollback() })

