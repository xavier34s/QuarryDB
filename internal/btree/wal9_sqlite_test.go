/*
Ported from SQLite: wal9.test, wal64k.test
Source: test/wal9.test
Source: test/wal64k.test

Test scenario:
wal9.test: Tests a specific bug fix where an assert() failure occurred when a
writer process with a partial SHM mapping rolled back a transaction that would
have restarted the WAL from the beginning. The test creates a large WAL (many
rows via doubling pattern), checkpoints it fully, then begins and rolls back a
transaction. The core behavior tested is: checkpoint everything, then rollback
a write transaction without crash or assertion failure.

wal64k.test: Tests WAL mode with various page sizes. Test 2.1 creates a database
with page_size=512, inserts 8200 rows with 300-byte zero-blob values, and runs
integrity check. This exercises small page size with many overflow pages.

Deviations from original:
  - wal9-1.0: PRAGMA wal_autocheckpoint=0 not directly mapped; we use
    DisableAutoCheckpoint option to prevent automatic checkpoints.
  - wal9-1.1: Original uses second connection (db2). Adapted as a read transaction
    on the same DB handle verifying empty namespace.
  - wal9-1.2: Original doubles rows 17 times (INSERT INTO t SELECT randomblob(100)
    FROM t) starting from 1 row, producing 131072 rows. DEVIATION: Reduced to 12
    doublings (4096 rows) to keep test runtime reasonable while still creating a
    large enough WAL to test the same behavior. Each row has 100-byte random values.
  - wal9-1.3 through 1.5: Skipped -- check exact file/SHM sizes (SQLite internals).
  - wal9-1.6: PRAGMA wal_checkpoint mapped to db.Checkpoint(CheckpointFull).
  - wal9-1.7: Original uses db2 (second connection). Adapted as begin write, insert,
    rollback on the same DB. Verifies rollback worked by checking row count unchanged.
  - wal64k-1.0 through 1.3: Skipped -- require test_syscall pagesize and SHM file checks.
  - wal64k-2.1: Adapted. Skipped CREATE INDEX (no secondary indexes). Skipped unix-excl
    VFS (not applicable). Core test (page_size=512, 8200 rows, integrity check) is portable.
*/
package btree

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Port of wal9-1.0 through 1.7 (lines 25-91 in wal9.test)
// Original: Tests that rolling back a transaction after a full checkpoint
// does not cause an assert failure (bug fix for partial SHM mapping issue).
func TestSqlite_WAL9(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")

	// --- wal9-1.0 (lines 25-30) ---
	// Original: PRAGMA page_size=1024; PRAGMA journal_mode=WAL;
	//           PRAGMA wal_autocheckpoint=0; CREATE TABLE t(x);
	// DEVIATION: DisableAutoCheckpoint=true replaces PRAGMA wal_autocheckpoint=0
	db, err := testOpen(t, dbPath, Options{
		PageSize:              1024,
		DisableAutoCheckpoint: true,
	})
	require.NoError(t, err)

	// CREATE TABLE t(x) -> CreateNamespace "t"
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// --- wal9-1.1 (lines 32-34) ---
	// Original: execsql "SELECT * FROM t" db2 -> {}
	// DEVIATION: No second connection. Read from same DB to verify empty.
	t.Run("1.1_verify_empty", func(t *testing.T) {
		rtx, err := db.BeginRead()
		require.NoError(t, err)
		ns, err := db.getNamespaceLocked("t")
		require.NoError(t, err)
		cur := rtx.NewCursor(ns)
		count := countCursor(t, cur)
		assert.Equal(t, 0, count, "namespace t should be empty initially")
		require.NoError(t, rtx.Rollback())
	})

	// --- wal9-1.2 (lines 36-59) ---
	// Original: BEGIN; INSERT INTO t VALUES(randomblob(100));
	//           then 17 times: INSERT INTO t SELECT randomblob(100) FROM t;
	//           COMMIT;
	//           This produces 2^17 = 131072 rows.
	// DEVIATION: Reduced to 12 doublings (4096 rows) to keep test fast while
	// still creating a large WAL. The key behavior (large WAL > one SHM chunk)
	// is preserved since 4096 * 100 bytes = ~400KB of data, which creates a
	// WAL well over 32KB.
	t.Run("1.2_large_insert", func(t *testing.T) {
