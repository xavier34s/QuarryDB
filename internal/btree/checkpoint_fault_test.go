//go:build vfs

package btree

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================================
// Reproducer tests for checkpoint backfill corruption on WriteAt failure.
//
// Bug hypothesis: During WAL checkpoint, if WriteAt to the DB file fails
// mid-backfill, some pages may be partially written. If nBackfill is
// advanced past the failure point (or the WAL is truncated despite the
// partial write), data committed to the WAL could be lost on reopen.
//
// These tests inject WriteAt faults via the VFS mechanism and verify
// that all committed data survives close/reopen.
// ============================================================================

// errInjectedIO is the sentinel error for injected I/O faults.
var errInjectedIO = errors.New("injected I/O fault")

// faultFile wraps a File and can inject WriteAt errors on demand.
type faultFile struct {
	File
	mu             sync.Mutex
	failWriteAt    bool
	writeAtCount   int
	failAfterN     int // fail WriteAt after this many successful calls (-1 = disabled)
	totalWriteAts  atomic.Int64
	failedWriteAts atomic.Int64
}

func (f *faultFile) WriteAt(b []byte, off int64) (int, error) {
	f.totalWriteAts.Add(1)
	f.mu.Lock()
	if f.failWriteAt {
		f.writeAtCount++
		if f.failAfterN >= 0 && f.writeAtCount > f.failAfterN {
			f.mu.Unlock()
			f.failedWriteAts.Add(1)
			return 0, errInjectedIO
		}
	}
	f.mu.Unlock()
	return f.File.WriteAt(b, off)
}

func (f *faultFile) enableFault(afterN int) {
	f.mu.Lock()
	f.failWriteAt = true
	f.failAfterN = afterN
	f.writeAtCount = 0
	f.mu.Unlock()
}

func (f *faultFile) disableFault() {
	f.mu.Lock()
	f.failWriteAt = false
	f.writeAtCount = 0
	f.mu.Unlock()
}

// openDBWithFault opens a DB and returns the faultFile for the DB file.
// The faultFile starts with faults disabled.
func openDBWithFault(t *testing.T, dir string, opts Options) (*DB, *faultFile) {
	t.Helper()
	path := filepath.Join(dir, "test.db")

	var dbFF *faultFile
	SetVFS(VFS{
		OpenFile: func(name string, flag int, perm os.FileMode) (File, error) {
			f, err := os.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			// Wrap the *.db file (not WAL or SHM)
			if strings.HasSuffix(name, ".db") && !strings.Contains(name, "-wal") && !strings.Contains(name, "-shm") {
				ff := &faultFile{File: f, failAfterN: -1}
				dbFF = ff
				return ff, nil
			}
			return f, nil
		},
	})
	t.Cleanup(ResetVFS)

	db, err := testOpen(t, path, opts)
	require.NoError(t, err)
	require.NotNil(t, dbFF, "DB file should have been opened")
	return db, dbFF
}

// writeDocuments writes n documents to a namespace, each with unique key and data.
func writeDocuments(t *testing.T, db *DB, nsName string, start, count int) {
	t.Helper()
	for i := start; i < start+count; i++ {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := tx.GetNamespace(nsName)
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		// Value encodes the document index and has enough data to span btree cells
		val := make([]byte, 200)
		binary.BigEndian.PutUint32(val, uint32(i))
		copy(val[4:], fmt.Sprintf("doc-%06d-payload", i))
		require.NoError(t, tx.Put(ns, key, val))
		require.NoError(t, tx.Commit())
	}
}

// verifyDocuments reads back all documents and checks for corruption.
func verifyDocuments(t *testing.T, db *DB, nsName string, count int) {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	ns, err := rtx.GetNamespace(nsName)
	require.NoError(t, err)

	for i := 0; i < count; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val, err := rtx.Get(ns, key)
		if !assert.NoErrorf(t, err, "doc %d: Get error", i) {
			continue
		}
		if !assert.Equalf(t, 200, len(val), "doc %d: wrong value length", i) {
			continue
		}
		gotIdx := binary.BigEndian.Uint32(val)
		assert.Equalf(t, uint32(i), gotIdx, "doc %d: wrong index in value", i)
	}

	actualCount, err := rtx.Count(ns)
	require.NoError(t, err)
	assert.Equal(t, count, actualCount, "document count mismatch")
}

// TestCheckpointBackfill_WriteAtFailure_NormalCloseReopen verifies that when
// WriteAt fails during an auto-checkpoint, a normal close/reopen preserves
// all committed data.
//
// Scenario:
//  1. Write 50 documents (triggers auto-checkpoint with low threshold)
//  2. Enable WriteAt fault on DB file
//  3. Write more documents (should trigger another auto-checkpoint that fails)
//  4. Disable WriteAt fault
//  5. Close DB (close-time checkpoint should succeed)
//  6. Reopen DB and verify all documents
func TestCheckpointBackfill_WriteAtFailure_NormalCloseReopen(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.AutoCheckpointAfter = 10 // Low threshold to trigger auto-checkpoint frequently
	opts.InProcess = true

	db, ff := openDBWithFault(t, dir, opts)

	// Create namespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Phase 1: write documents without fault (auto-checkpoints should succeed)
	writeDocuments(t, db, "data", 0, 50)

	// Phase 2: enable fault and write more (auto-checkpoint should fail)
	ff.enableFault(2) // Allow 2 successful writes, then fail
	writeDocuments(t, db, "data", 50, 20)
	t.Logf("After fault phase: total WriteAts=%d, failed=%d",
		ff.totalWriteAts.Load(), ff.failedWriteAts.Load())

	// Phase 3: disable fault and close (close-time checkpoint should succeed)
	ff.disableFault()
	require.NoError(t, db.Close())

	// Phase 4: reopen without fault injection and verify all data
	ResetVFS()
	path := filepath.Join(dir, "test.db")
	db2, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	verifyDocuments(t, db2, "data", 70)
}

// TestCheckpointBackfill_WriteAtFailure_CloseWithFault verifies that when
// WriteAt fails during BOTH auto-checkpoint AND close-time checkpoint,
// the WAL is not truncated and all data survives reopen via WAL replay.
//
// Scenario:
//  1. Write documents with auto-checkpoint disabled
//  2. Enable WriteAt fault on DB file
//  3. Close DB (close-time checkpoint fails, WAL should NOT be truncated)
//  4. Reopen DB (WAL recovery replays all frames)
//  5. Verify all documents
func TestCheckpointBackfill_WriteAtFailure_CloseWithFault(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.DisableAutoCheckpoint = true
	opts.InProcess = true

	db, ff := openDBWithFault(t, dir, opts)

	// Create namespace and write data
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	writeDocuments(t, db, "data", 0, 100)

	// Enable fault: close-time checkpoint will fail
	ff.enableFault(0) // Fail immediately on any WriteAt

	// Close — checkpoint should fail, WAL preserved
	err = db.Close()
	// Close itself should succeed even if checkpoint fails
	// (checkpointPassive error is handled, WAL is not truncated)
	t.Logf("Close error (expected nil): %v", err)

	ff.disableFault()

	// Reopen: WAL recovery should replay all frames
	ResetVFS()
	path := filepath.Join(dir, "test.db")
	db2, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	verifyDocuments(t, db2, "data", 100)
}

// TestCheckpointBackfill_WriteAtFailure_PartialThenSuccessful verifies the
// scenario where a checkpoint partially writes to the DB, fails, then a
// subsequent checkpoint succeeds and overwrites the partial data.
//
// Scenario:
//  1. Write documents
//  2. Trigger manual checkpoint with WriteAt fault (partial backfill)
//  3. Verify nBackfill was NOT advanced
//  4. Trigger manual checkpoint without fault (should succeed)
//  5. Close and reopen
//  6. Verify all documents
func TestCheckpointBackfill_WriteAtFailure_PartialThenSuccessful(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.DisableAutoCheckpoint = true
	opts.InProcess = true

	db, ff := openDBWithFault(t, dir, opts)

	// Create namespace and write enough data to have multiple WAL frames
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	writeDocuments(t, db, "data", 0, 50)

	// Check nBackfill before fault checkpoint
	nBackfillBefore := db.pager.wal.index.nBackfill.Load()
	t.Logf("nBackfill before faulty checkpoint: %d", nBackfillBefore)
	t.Logf("maxFrame: %d", db.pager.wal.index.maxFrame.Load())

	// Trigger checkpoint with fault: should fail mid-backfill.
	// Fault after 2 page writes so the checkpoint is genuinely partial even for
	// the compact tree the index-btree balancer now produces (50 docs / 200B at
	// pageSize 4096 fit in ~5 pages after balance_nonroot's tighter fill, down
	// from 6). A higher threshold could exceed the page count and let the
	// checkpoint complete, defeating the partial-checkpoint assertion.
	ff.enableFault(2) // Allow 2 page writes, then fail
	err = db.Checkpoint(CheckpointFull)
	assert.Error(t, err, "checkpoint should fail due to WriteAt fault")
	t.Logf("Faulty checkpoint error: %v", err)

	// Verify nBackfill was NOT advanced
	nBackfillAfter := db.pager.wal.index.nBackfill.Load()
	t.Logf("nBackfill after faulty checkpoint: %d", nBackfillAfter)
	assert.Equal(t, nBackfillBefore, nBackfillAfter,
		"nBackfill should not advance after failed checkpoint")

	// Data should still be readable via WAL
	verifyDocuments(t, db, "data", 50)

	// Now checkpoint without fault: should succeed
	ff.disableFault()
	require.NoError(t, db.Checkpoint(CheckpointFull))

	nBackfillFinal := db.pager.wal.index.nBackfill.Load()
	t.Logf("nBackfill after successful checkpoint: %d", nBackfillFinal)
	assert.Greater(t, nBackfillFinal, nBackfillBefore,
		"nBackfill should advance after successful checkpoint")

	// Close and reopen
	require.NoError(t, db.Close())

	ResetVFS()
	path := filepath.Join(dir, "test.db")
	db2, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	verifyDocuments(t, db2, "data", 50)
}

// TestCheckpointBackfill_WriteAtFailure_MultipleRounds verifies that multiple
// rounds of failed checkpoints followed by successful writes don't cause
// cumulative corruption.
//
// Scenario:
//  1. Write batch 1, fail checkpoint
//  2. Write batch 2, fail checkpoint
//  3. Write batch 3, fail checkpoint
//  4. Successful close-time checkpoint
//  5. Reopen and verify all batches
func TestCheckpointBackfill_WriteAtFailure_MultipleRounds(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.AutoCheckpointAfter = 5 // Very low threshold
	opts.InProcess = true

	db, ff := openDBWithFault(t, dir, opts)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	totalDocs := 0

	// Round 1: write with fault active
	ff.enableFault(3)
	writeDocuments(t, db, "data", totalDocs, 20)
	totalDocs += 20
	t.Logf("Round 1: failed WriteAts=%d", ff.failedWriteAts.Load())

	// Round 2: more writes with fault still active
	ff.enableFault(1) // even more aggressive fault
	writeDocuments(t, db, "data", totalDocs, 20)
	totalDocs += 20
	t.Logf("Round 2: failed WriteAts=%d", ff.failedWriteAts.Load())

	// Round 3: yet more writes
	ff.enableFault(2)
	writeDocuments(t, db, "data", totalDocs, 20)
	totalDocs += 20
	t.Logf("Round 3: failed WriteAts=%d", ff.failedWriteAts.Load())

	// Verify data is readable while DB is still open
	verifyDocuments(t, db, "data", totalDocs)

	// Close with fault disabled — checkpoint should succeed
	ff.disableFault()
	require.NoError(t, db.Close())

	// Reopen and verify
	ResetVFS()
	path := filepath.Join(dir, "test.db")
	db2, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	verifyDocuments(t, db2, "data", totalDocs)
}

// TestCheckpointBackfill_WriteAtFailure_LargeValues tests with large values
// that span overflow pages, making corruption more likely to manifest.
func TestCheckpointBackfill_WriteAtFailure_LargeValues(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.AutoCheckpointAfter = 20
	opts.InProcess = true

	db, ff := openDBWithFault(t, dir, opts)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Write documents with large values (spans overflow pages)
	numDocs := 30
	for i := 0; i < numDocs; i++ {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := tx.GetNamespace("data")
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		// Large value: ~8KB per document, will span overflow pages with 4KB page size
		val := make([]byte, 8000)
		binary.BigEndian.PutUint32(val, uint32(i))
		for j := 4; j < len(val); j++ {
			val[j] = byte(i + j)
		}
		require.NoError(t, tx.Put(ns, key, val))
		require.NoError(t, tx.Commit())
	}

	// Enable fault and write more large documents
	ff.enableFault(4)
	for i := numDocs; i < numDocs+10; i++ {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := tx.GetNamespace("data")
		require.NoError(t, err)
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := make([]byte, 8000)
		binary.BigEndian.PutUint32(val, uint32(i))
		for j := 4; j < len(val); j++ {
			val[j] = byte(i + j)
		}
		require.NoError(t, tx.Put(ns, key, val))
		require.NoError(t, tx.Commit())
	}
	numDocs += 10

	// Disable fault and close
	ff.disableFault()
	require.NoError(t, db.Close())

	// Reopen and verify all documents including large values
	ResetVFS()
	path := filepath.Join(dir, "test.db")
	db2, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer func() { _ = db2.Close() }()

	rtx, err := db2.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	ns, err := rtx.GetNamespace("data")
	require.NoError(t, err)

	for i := 0; i < numDocs; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val, err := rtx.Get(ns, key)
		if !assert.NoErrorf(t, err, "doc %d: Get error", i) {
			continue
		}
		if !assert.Equalf(t, 8000, len(val), "doc %d: wrong value length", i) {
			continue
		}
		gotIdx := binary.BigEndian.Uint32(val)
		assert.Equalf(t, uint32(i), gotIdx, "doc %d: wrong index in value", i)
	}
}

// TestCheckpointBackfill_SilentCorruption_WriteAtGarbles tests the scenario
// where WriteAt "succeeds" but writes garbled data (simulating silent disk
// corruption). This is the most dangerous fault: the checkpoint thinks it
// succeeded, advances nBackfill, and truncates the WAL. On reopen, the DB
// file has corrupt pages with no WAL to replay from.
func TestCheckpointBackfill_SilentCorruption_WriteAtGarbles(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.DisableAutoCheckpoint = true
	opts.InProcess = true

	path := filepath.Join(dir, "test.db")

	garbleActive := atomic.Bool{}
	garbleCount := atomic.Int64{}

	SetVFS(VFS{
		OpenFile: func(name string, flag int, perm os.FileMode) (File, error) {
			f, err := os.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if strings.HasSuffix(name, ".db") && !strings.Contains(name, "-wal") && !strings.Contains(name, "-shm") {
				return &garbleFile{
					File:         f,
					garbleActive: &garbleActive,
					garbleCount:  &garbleCount,
				}, nil
			}
			return f, nil
		},
	})
	t.Cleanup(ResetVFS)

	db, err := testOpen(t, path, opts)
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
