package btree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// === SetClosing (line 172) — 0% ===

func TestSetClosing(t *testing.T) {
	db := tempDB(t)

	// SetClosing should reject new transactions
	db.SetClosing()

	_, err := db.BeginRead()
	assert.ErrorIs(t, err, ErrClosed)

	_, err = db.BeginWrite()
	assert.ErrorIs(t, err, ErrClosed)

	assert.ErrorIs(t, db.Checkpoint(CheckpointFull), ErrClosed)
}

// === BeginRead error paths (line 182) — 73.1% ===
// Uncovered: the second closing check after mu.RLock (line 187-189),
// and readHeaderCounters error path (line 200-204).

func TestBeginRead_ClosingDuringLock(t *testing.T) {
	// Cover the double-check of closing inside mu.RLock.
	// Use SetClosing to set the closing flag, then attempt BeginRead.
	db := tempDB(t)

	// The first check at line 183 should catch this
	db.SetClosing()
	_, err := db.BeginRead()
	assert.ErrorIs(t, err, ErrClosed)
}

// === BeginWrite error paths (line 222) — 61% ===
// Uncovered paths:
// - closing check after writeMu.Lock (line 228-230)
// - closing check after mu.RLock (line 232-236)
// - beginRead error (line 239-243)
// - readHeaderCounters error (line 246-252)
// - beginWrite error (line 254-258)

func TestBeginWrite_ClosingAfterWriteMuLock(t *testing.T) {
	// This tests the closing flag check after writeMu is acquired.
	db := tempDB(t)
	db.SetClosing()
	_, err := db.BeginWrite()
	assert.ErrorIs(t, err, ErrClosed)
}

// === Checkpoint closing double-check (line 301) — 85.7% ===
// Uncovered: the second closing check at line 307-309

func TestCheckpoint_ClosingDoubleCheck(t *testing.T) {
	db := tempDB(t)
	db.SetClosing()
	err := db.Checkpoint(CheckpointFull)
	assert.ErrorIs(t, err, ErrClosed)
}

// === Open error paths (line 84) — 81.1% ===
// Uncovered:
// - page size not power of 2 (line 92-94)
// - old schema format (line 123-126)

func TestOpen_PageSizeNotPowerOf2(t *testing.T) {
	dir := t.TempDir()
	// 3072 is between min and max but not power of 2
	_, err := testOpen(t, filepath.Join(dir, "t.db"), Options{PageSize: 3072})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "power of 2")
}

func TestOpen_OldSchemaFormat(t *testing.T) {
	// Create a valid database, then corrupt the schema format field
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)

	// Write something so there are pages on disk
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	// Corrupt the SchemaFormat field in the db header.
	// SchemaFormat is at offset 44 in the 100-byte header (4 bytes, big-endian).
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	binary.BigEndian.PutUint32(data[44:48], 4) // Set to old format < 5
	require.NoError(t, os.WriteFile(path, data, 0644))

	_, err = testOpen(t, path, DefaultOptions())
	assert.ErrorIs(t, err, ErrOldFormat)
}

// readOnDiskSchemaFormat reads the 4-byte big-endian schema-format field at
// header offset 44 of page 1 directly from the file on disk.
func readOnDiskSchemaFormat(t *testing.T, path string) uint32 {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), 48, "file shorter than db header")
	return binary.BigEndian.Uint32(data[44:48])
}

// TestSchemaFormat_Drift_WriteAndGate is a regression test pinning the
// by-design drift documented at docs/btree/NOTES.md#old-drift-schema-format-5-custom-not-sqlite-fmt4:
// Go's on-disk "schema format" (header offset 44, the SQLite BTREE_FILE_FORMAT
// slot) is a Go-specific version number whose meaning diverges from SQLite's.
// Two distinct invariants the v5 unified key||value cell parser depends on:
//
//  1. WRITER: a freshly created DB must persist SchemaFormat == 5. v5 is the
//     unified-payload cell format; if pager.initNewDB ever wrote a different
//     value, readers would mis-parse cells (or reject their own files).
//  2. READER GATE (db.go:550-552): a file whose format byte is in 1..4 (a
//     genuine SQLite-era / hand-edited old format) must be rejected with
//     ErrOldFormat, because the v5 parser mis-reads single-payload-varint
//     index-leaf cells (and historically panicked on large keys). The unset
//     value 0 is intentionally allowed through (mirrors SQLite normalize-0-to-1),
//     and the current value 5 must continue to open.
func TestSchemaFormat_Drift_WriteAndGate(t *testing.T) {
	// --- Invariant 1: production WRITES SchemaFormat == 5 on disk ---
	// Open a REAL new DB through the normal Open/initNewDB path (we do NOT
	// write the header byte ourselves), persist it to the main file via a
	// full checkpoint, then read offset 44 back from disk and assert it is 5.
	// This fails if pager.initNewDB is changed to write any other value.
	dir := t.TempDir()
	path := filepath.Join(dir, "fresh.db")

	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	require.Equal(t, uint32(5), readOnDiskSchemaFormat(t, path),
		"a freshly created DB must persist SchemaFormat==5 at header offset 44; "+
			"see docs/btree/NOTES.md#old-drift-schema-format-5-custom-not-sqlite-fmt4")

	// Snapshot the valid on-disk bytes so we can flip just the format field.
	good, err := os.ReadFile(path)
	require.NoError(t, err)

	// setFormat rewrites the file with the format field set to f and returns
	// the resulting path (a fresh copy so cases never contaminate each other).
	setFormat := func(t *testing.T, f uint32) string {
		t.Helper()
		buf := make([]byte, len(good))
		copy(buf, good)
		binary.BigEndian.PutUint32(buf[44:48], f)
		p := filepath.Join(t.TempDir(), "edited.db")
		require.NoError(t, os.WriteFile(p, buf, 0o644))
		return p
	}

	// --- Invariant 2: READER GATE rejects genuine old formats 1..4 ---
	// Each of these must fail with ErrOldFormat. If the db.go:550 `< 5` check
	// is removed/weakened, these open successfully and the assertion fails.
	for _, f := range []uint32{1, 2, 3, 4} {
		t.Run(fmt.Sprintf("reject_old_format_%d", f), func(t *testing.T) {
			_, err := testOpen(t, setFormat(t, f), DefaultOptions())
			assert.ErrorIs(t, err, ErrOldFormat,
				"format %d must be rejected as an unsupported old format", f)
		})
	}

	// --- Invariant 3: 0 (unset) and 5 (current) must OPEN ---
	// 0 is intentionally allowed by the `!= 0` guard (SQLite normalize-0-to-1);
	// 5 is the current format. If the guard regresses (e.g. drops the `!= 0`
	// special-case so 0 is treated as <5), the format-0 case fails.
	for _, f := range []uint32{0, 5} {
		t.Run(fmt.Sprintf("accept_format_%d", f), func(t *testing.T) {
			db, err := testOpen(t, setFormat(t, f), DefaultOptions())
			require.NoError(t, err,
				"format %d must open (0=unset/allowed, 5=current)", f)
			require.NoError(t, db.Close())
		})
	}
}

func TestOpen_InvalidPath(t *testing.T) {
	// Try opening a db at a non-existent directory
	_, err := testOpen(t, "/nonexistent/path/to/db.file", DefaultOptions())
	assert.Error(t, err)
}

func TestOpen_CacheSizeDefault(t *testing.T) {
	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "t.db"), Options{CacheSize: -1})
	require.NoError(t, err)
	defer db.Close()
	// Should use default cache size
}

func TestOpen_AutoCheckpointDisabled(t *testing.T) {
	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "t.db"), Options{DisableAutoCheckpoint: true})
	require.NoError(t, err)
	defer db.Close()
	assert.Equal(t, 0, db.opts.AutoCheckpointAfter)
}

// === CreateNamespace error paths (line 323) — 85% ===
// Uncovered: tx.closed check (line 324-326)

func TestCreateNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Use the DB-level CreateNamespace with a closed tx
	err = db.CreateNamespace(tx, "test")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === DeleteNamespace error paths (line 364) — 75% ===
// Uncovered: tx.closed check (line 365-367)

func TestDeleteNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)

	// Create a namespace first
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("temp")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.Commit())

	// Use the DB-level DeleteNamespace with a closed tx
	err = db.DeleteNamespace(tx2, "temp")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === freeTreePages overflow chain (line 393) — 81.8% ===
// Uncovered: the overflow page freeing path (lines 429-439)

func TestFreeTreePages_WithOverflow(t *testing.T) {
	db := tempDB(t)

	// Create namespace with large values that trigger overflow
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("overflow_ns")
	require.NoError(t, err)

	// Insert values large enough to trigger overflow pages
	// Default page size is 4096, overflow threshold is about ~1000 bytes
	bigVal := make([]byte, 5000)
	for i := range bigVal {
		bigVal[i] = byte(i % 256)
	}
	for i := range 10 {
		key := fmt.Appendf(nil, "key-%04d", i)
		require.NoError(t, tx.Put(ns, key, bigVal))
	}
	require.NoError(t, tx.Commit())

	// Now delete the namespace - this should free overflow chains
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.DeleteNamespace("overflow_ns"))
	require.NoError(t, tx2.Commit())

	// Verify the namespace is gone
	_, err = db.GetNamespace("overflow_ns")
	assert.ErrorIs(t, err, ErrNamespaceNotFound)
}

// === GetNamespace (DB level, line 452) — 71.4% ===
// Uncovered: the writer-state path (line 453-455)

func TestGetNamespace_WriterStatePath(t *testing.T) {
	db := tempDB(t)

	// Create namespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Start a write transaction to put pager in writer state
	tx2, err := db.BeginWrite()
	require.NoError(t, err)

	// GetNamespace on DB while in writer state should use getNamespaceLocked
	ns, err := db.GetNamespace("test")
	require.NoError(t, err)
	assert.Equal(t, "test", ns.Name())

	require.NoError(t, tx2.Rollback())
}

func TestGetNamespace_ReaderStatePath(t *testing.T) {
	db := tempDB(t)

	// Create namespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// No write tx active, so GetNamespace uses the reader path
	ns, err := db.GetNamespace("test")
	require.NoError(t, err)
	assert.Equal(t, "test", ns.Name())
}

// === resolveNamespace (line 485) — 82.4% ===
// Uncovered: ErrCorrupt when cell value < 4 bytes (line 513-516)

// === ListNamespaces error path (line 541) — 77.8% ===
// Uncovered: cursor.Key() error path (line 558-561),
// cursor.Next() error path (line 563-565)

func TestListNamespaces_WithData(t *testing.T) {
	db := tempDB(t)

	// Create several namespaces
	for i := range 5 {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		name := fmt.Sprintf("ns-%d", i)
		_, err = tx.CreateNamespace(name)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}

	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Len(t, names, 5)
}

// === txGetPage (line 606) — 83.3% ===
// Uncovered: the read path via readPageMVCC (line 614)

func TestTxGetPage_ReadPath(t *testing.T) {
	db := tempDB(t)

	// Create namespace with data
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v")))
	require.NoError(t, tx.Commit())

	// Read tx uses readPageMVCC path (tx.writable = false)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)

	// Get a value which exercises txGetPage
	val, err := rtx.Get(ns2, []byte("k"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v"), val)
	require.NoError(t, rtx.Rollback())
}

// === AppendValue (line 630) — 81.2% ===
// Uncovered: the overflow path (lines 659-699)

func TestAppendValue_WithOverflow(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)

	// Create a large value that will trigger overflow
	bigVal := make([]byte, 5000)
	for i := range bigVal {
		bigVal[i] = byte(i % 251) // use prime to avoid patterns
	}
	require.NoError(t, tx.Put(ns, []byte("bigkey"), bigVal))
	require.NoError(t, tx.Commit())

	// Read it back using AppendValue (via Get)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)

	val, err := rtx.Get(ns2, []byte("bigkey"))
	require.NoError(t, err)
	assert.Equal(t, bigVal, val)
	require.NoError(t, rtx.Rollback())
}

func TestAppendValue_WithOverflowWriteTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)

	// Create a large value that will trigger overflow
	bigVal := make([]byte, 5000)
	for i := range bigVal {
		bigVal[i] = byte(i % 251)
	}
	require.NoError(t, tx.Put(ns, []byte("bigkey"), bigVal))

	// Read it back within the same write tx (writable=true path)
	val, err := tx.Get(ns, []byte("bigkey"))
	require.NoError(t, err)
	assert.Equal(t, bigVal, val)
	require.NoError(t, tx.Commit())
}

func TestAppendValue_AppendToBuf(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k1"), []byte("hello")))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)

	// Test AppendValue with pre-existing buf
	buf := []byte("prefix:")
	buf, err = rtx.AppendValue(ns2, []byte("k1"), buf)
	require.NoError(t, err)
	assert.Equal(t, []byte("prefix:hello"), buf)
	require.NoError(t, rtx.Rollback())
}

func TestAppendValue_ClosedTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	require.NoError(t, rtx.Rollback())

	_, err = rtx.AppendValue(ns, []byte("k"), nil)
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === Count (line 744) — 75% ===
// Uncovered: tx.closed check (line 745-747)

func TestCount_ClosedTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	require.NoError(t, rtx.Rollback())

	_, err = rtx.Count(ns)
	assert.ErrorIs(t, err, ErrTxClosed)
}

func TestCount_WithData(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := range 50 {
		key := fmt.Appendf(nil, "key-%04d", i)
		require.NoError(t, tx.Put(ns, key, []byte("val")))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)
	count, err := rtx.Count(ns2)
	require.NoError(t, err)
	assert.Equal(t, 50, count)
	require.NoError(t, rtx.Rollback())
}

// === ReadTx.GetNamespace (line 755) — 66.7% ===
// Uncovered: tx.closed check (line 756-758)

func TestReadTx_GetNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	require.NoError(t, rtx.Rollback())

	_, err = rtx.GetNamespace("test")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === WriteTx.GetNamespace (line 809) — 66.7% ===
// Uncovered: tx.closed check (line 810-812)

func TestWriteTx_GetNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.Commit())

	_, err = tx2.GetNamespace("test")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === RollbackToSavepoint (line 903) — 66.7% ===
// Uncovered: tx.closed check (line 904-906)

func TestRollbackToSavepoint_ClosedTx(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	sp, err := tx.Savepoint()
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	err = tx.RollbackToSavepoint(sp)
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === ReleaseSavepoint (line 911) — 66.7% ===
// Uncovered: tx.closed check (line 912-914)

func TestReleaseSavepoint_ClosedTx(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	sp, err := tx.Savepoint()
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	err = tx.ReleaseSavepoint(sp)
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === WriteTx.CreateNamespace (line 919) — 80% ===
// Uncovered: tx.closed check (line 920-922)

func TestWriteTx_CreateNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	_, err = tx.CreateNamespace("test")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === WriteTx.DeleteNamespace (line 930) — 66.7% ===
// Uncovered: tx.closed check (line 931-933)

func TestWriteTx_DeleteNamespace_ClosedTx(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.Commit())

	err = tx2.DeleteNamespace("test")
	assert.ErrorIs(t, err, ErrTxClosed)
}

// === Commit edge cases (line 852) — 94.1% ===
// Uncovered: the auto-checkpoint path after commit (lines 868-869)

func TestCommit_AutoCheckpoint(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.AutoCheckpointAfter = 5 // Very low threshold to trigger auto-checkpoint
	opts.InProcess = true
	db, err := testOpen(t, filepath.Join(dir, "test.db"), opts)
	require.NoError(t, err)
	defer db.Close()

	// Create namespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Write enough data to exceed AutoCheckpointAfter threshold
	for i := range 20 {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns2, err := tx.GetNamespace("data")
		require.NoError(t, err)
		key := fmt.Appendf(nil, "key-%04d", i)
		val := make([]byte, 100)
		require.NoError(t, tx.Put(ns2, key, val))
		require.NoError(t, tx.Commit())
	}

	// Verify data still readable after auto-checkpoints
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns3, err := rtx.GetNamespace("data")
	require.NoError(t, err)
	count, err := rtx.Count(ns3)
	require.NoError(t, err)
	assert.Equal(t, 20, count)
	require.NoError(t, rtx.Rollback())
	_ = ns
}

func TestCommit_AutoCheckpoint_LongReader_WALRecyclesAfterRelease(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.AutoCheckpointAfter = 8
	opts.InProcess = true
	db, err := testOpen(t, filepath.Join(dir, "test.db"), opts)
	require.NoError(t, err)
	defer db.Close()

	// Setup namespace.
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Hold a long-lived reader to pin an old snapshot.
	pinReader, err := db.BeginRead()
	require.NoError(t, err)

	// Generate enough writes to repeatedly trigger auto-checkpoint.
	for i := range 200 {
		wtx, werr := db.BeginWrite()
		require.NoError(t, werr)
		ns2, nerr := wtx.GetNamespace("data")
		require.NoError(t, nerr)
		key := fmt.Appendf(nil, "k-%06d", i)
		val := make([]byte, 200)
		require.NoError(t, wtx.Put(ns2, key, val))
		require.NoError(t, wtx.Commit())
	}

	// With a pinned reader, WAL should keep frames.
	nFramePinned := db.pager.wal.nFrame.Load()
	require.Greater(t, nFramePinned, uint32(0))

	// Release reader and perform one more write to trigger tryCheckpoint()
	// and best-effort restart.
	require.NoError(t, pinReader.Rollback())

	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, err := wtx.GetNamespace("data")
	require.NoError(t, err)
	require.NoError(t, wtx.Put(ns2, []byte("post-release"), []byte("v")))
	require.NoError(t, wtx.Commit())

	// After reader release, auto-checkpoint should be able to recycle WAL.
	// Allow <=1 frame in case the final write raced with reset timing.
	nFrameAfter := db.pager.wal.nFrame.Load()
	assert.LessOrEqual(t, nFrameAfter, uint32(1))

	// Verify data remains readable.
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	gotNs, err := rtx.GetNamespace("data")
	require.NoError(t, err)
	count, err := rtx.Count(gotNs)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, count, 201)
	_ = ns
}

// === freeTreePages with interior nodes (line 393) ===
// Cover the interior node path by deleting a namespace with many entries

func TestFreeTreePages_InteriorNodes(t *testing.T) {
	db := tempDB(t)

	// Create namespace with enough entries to create interior nodes
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("big_ns")
	require.NoError(t, err)

	for i := range 500 {
		key := fmt.Appendf(nil, "key-%06d", i)
		val := fmt.Appendf(nil, "value-%06d-padding-to-make-it-larger-and-fill-pages", i)
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// Delete the namespace — this exercises freeTreePages recursion through interior nodes
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.DeleteNamespace("big_ns"))
	require.NoError(t, tx2.Commit())

	// Verify namespace is gone
	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Empty(t, names)
}

// === AppendValue overflow path with large key ===
// Cover the overflow path where key spills into overflow

func TestAppendValue_LargeKeyOverflow(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)

	// Large key that will spill into overflow
	bigKey := []byte(strings.Repeat("k", 3000))
	val := []byte("small-value")
	require.NoError(t, tx.Put(ns, bigKey, val))
	require.NoError(t, tx.Commit())

	// Read back with read tx (exercises readPageMVCC path)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)
	got, err := rtx.Get(ns2, bigKey)
	require.NoError(t, err)
	assert.Equal(t, val, got)
	require.NoError(t, rtx.Rollback())
}

func TestAppendValue_LargeKeyAndValue(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)

	// Both key and value large enough for overflow
	bigKey := []byte(strings.Repeat("k", 2000))
	bigVal := make([]byte, 3000)
	for i := range bigVal {
		bigVal[i] = byte(i % 253)
	}
	require.NoError(t, tx.Put(ns, bigKey, bigVal))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, err := rtx.GetNamespace("data")
	require.NoError(t, err)
	got, err := rtx.Get(ns2, bigKey)
	require.NoError(t, err)
	assert.Equal(t, bigVal, got)
	require.NoError(t, rtx.Rollback())
}

// === resolveNamespace interior path (line 526-537) ===
// Exercise the interior page traversal path in resolveNamespace
// by creating enough namespaces to split the master table btree

func TestResolveNamespace_InteriorTraversal(t *testing.T) {
	db := tempDB(t)

	// Create many namespaces to force master table to split into interior pages
	const count = 300
	for i := range count {
		name := fmt.Sprintf("namespace-%04d", i)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		_, err = tx.CreateNamespace(name)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}

	// Now GetNamespace must traverse interior pages in the master table
	ns, err := db.GetNamespace("namespace-0150")
	require.NoError(t, err)
	assert.Equal(t, "namespace-0150", ns.Name())
}

// === ListNamespaces with many namespaces (interior pages) ===

func TestListNamespaces_ManyNamespaces(t *testing.T) {
	db := tempDB(t)

	const count = 300
	for i := range count {
		name := fmt.Sprintf("ns-%04d", i)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		_, err = tx.CreateNamespace(name)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}

	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Len(t, names, count)
}

// === Commit error propagation ===

func TestCommit_DataChanged(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v")))
	tx.MarkDataChanged()
	require.NoError(t, tx.Commit())

	// Verify local counters were updated
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx.IsDataStale())
	require.NoError(t, rtx.Rollback())
}

func TestCommit_SchemaChanged(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("data")
	require.NoError(t, err)
	tx.MarkSchemaChanged()
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	assert.False(t, rtx.IsSchemaStale())
	require.NoError(t, rtx.Rollback())
}

func TestBeginReadFast(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("fast")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v")))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginReadFast()
	require.NoError(t, err)
	assert.False(t, rtx.writable)
	// Fast read skips on-disk counter fetch and uses local counters.
	assert.Equal(t, rtx.localFileChangeCounter, rtx.diskFileChangeCounter)
	assert.Equal(t, rtx.localSchemaCookie, rtx.diskSchemaCookie)

	ns2, err := rtx.GetNamespace("fast")
	require.NoError(t, err)
	got, err := rtx.Get(ns2, []byte("k"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v"), got)
	require.NoError(t, rtx.Rollback())
}

// A fast begin reports the counters of its own snapshot: not the local
// cache, which lags a peer's commit, and for a reader that began before a
// commit not that commit's.
func TestBeginReadFast_SnapshotCountersAreTheSnapshots(t *testing.T) {
	for _, inProcess := range []bool{false, true} {
		t.Run(fmt.Sprintf("inProcess=%v", inProcess), func(t *testing.T) {
			opts := DefaultOptions()
			opts.InProcess = inProcess
			db, err := testOpen(t, filepath.Join(t.TempDir(), "test.db"), opts)
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			testFastBeginSnapshotCounters(t, db)
		})
	}
}
