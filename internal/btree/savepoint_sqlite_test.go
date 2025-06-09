/*
Ported from SQLite: savepoint.test
Source: test/savepoint.test

Test scenario:
Tests the SAVEPOINT, RELEASE, and ROLLBACK TO commands. Covers basic
savepoint creation, release, and rollback (groups 1-2); oddly named
savepoints mapped to integer IDs (group 8); and insert + savepoint +
rollback + full transaction rollback (group 17). The original file also
covers lock status in rollback mode, schema DDL inside savepoints,
incremental blob operations, auto_vacuum, authorization callbacks,
ATTACH databases, ON CONFLICT ROLLBACK, journal_mode=off, and
multi-client locking — all of which are out of scope for our WAL-only
key-value btree.

Deviations from original:
  - savepoint-1.*: SQLite uses named savepoints outside explicit transactions
    (implicit auto-commit transaction). Our API requires savepoints within a
    WriteTx, so each test is wrapped in BeginWrite/Commit.
  - savepoint-1.3: SQLite tests SAVEPOINT + db close without RELEASE.
    Adapted as BeginWrite + Savepoint + db.Close() without Commit.
  - savepoint-1.6: Skipped — tests COMMIT of implicit auto-commit tx (SQL-only).
  - savepoint-1.7: Skipped — wal_check_journal_mode (always WAL).
  - savepoint-2.12: Skipped — wal_check_journal_mode.
  - savepoint-3.*: Skipped — lock_status in rollback mode only (WAL-only btree).
  - savepoint-4.*: Skipped — DDL (CREATE/DROP TABLE) inside savepoints.
  - savepoint-5.*: Skipped — incrblob, multi-handle locking.
  - savepoint-6.*: Skipped — incremental vacuum.
  - savepoint-7.*: Skipped — incremental vacuum + DDL.
  - savepoint-8-1, 8-2: SQLite tests quoted/whitespace savepoint names.
    Our API uses integer IDs; adapted as basic savepoint create + release.
  - savepoint-9.*: Skipped — authorization callbacks.
  - savepoint-10.*: Skipped — ATTACH databases.
  - savepoint-11.*: Skipped — auto_vacuum + DDL.
  - savepoint-12.*: Skipped — ON CONFLICT ROLLBACK with UNIQUE constraints.
  - savepoint-13.*: Skipped — journal_mode=off (rollback mode only).
  - savepoint-14.*, 15.*, 16.*: Skipped — multi-client (multi-process) tests.
  - savepoint-17.1: CREATE TABLE inside BEGIN is out of scope. Adapted by
    creating namespace before the main tx, testing data insert + savepoint +
    rollback + full tx rollback.
  - savepoint-17.2: Skipped — tests schema cache cleanup after ROLLBACK (SQL-only).
*/
package btree

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Port of savepoint-1.* (lines 26-96 in savepoint.test)
// Original: Tests that SAVEPOINT, RELEASE and ROLLBACK TO are correctly
// parsed, and that the auto-commit flag is correctly set and unset.
func TestSqlite_Savepoint_1(t *testing.T) {
	// --- savepoint-1.1 (lines 26-32) ---
	// Original: SAVEPOINT sp1; RELEASE sp1; — basic create and release.
	// DEVIATION: Wrapped in BeginWrite/Commit since our API requires explicit tx.
	t.Run("1.1", func(t *testing.T) {
		db := tempDB(t)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		sp, err := tx.Savepoint()
		require.NoError(t, err)
		require.NoError(t, tx.ReleaseSavepoint(sp))
		require.NoError(t, tx.Commit())
	})

	// --- savepoint-1.2 (lines 33-38) ---
	// Original: SAVEPOINT sp1; ROLLBACK TO sp1; — basic create and rollback to.
	// DEVIATION: Wrapped in BeginWrite/Commit.
	t.Run("1.2", func(t *testing.T) {
		db := tempDB(t)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		sp, err := tx.Savepoint()
		require.NoError(t, err)
		require.NoError(t, tx.RollbackToSavepoint(sp))
		require.NoError(t, tx.Commit())
	})

	// --- savepoint-1.3 (lines 39-43) ---
	// Original: SAVEPOINT sp1; db close — close without release should be safe.
	// DEVIATION: In SQLite, db close implicitly rolls back any active transaction.
	// In our API, we must explicitly rollback the tx before closing. We verify
	// that rollback succeeds after creating a savepoint without releasing it.
	t.Run("1.3", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "test.db")
		db, err := testOpen(t, path, DefaultOptions())
		require.NoError(t, err)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		_, err = tx.Savepoint()
		require.NoError(t, err)
		// Rollback tx (implicit in SQLite's db close), then close
		require.NoError(t, tx.Rollback())
		require.NoError(t, db.Close())
	})

	// --- savepoint-1.4.1 (lines 44-51) ---
	// Original: SAVEPOINT sp1; SAVEPOINT sp2; RELEASE sp1; — releasing outer
	// releases both. sqlite3_get_autocommit returns 1 (back to autocommit).
	// DEVIATION: Our API uses integer IDs. Releasing the outer savepoint
	// releases all nested ones.
	t.Run("1.4.1", func(t *testing.T) {
		db := tempDB(t)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		sp1, err := tx.Savepoint()
		require.NoError(t, err)
		_, err = tx.Savepoint()
		require.NoError(t, err)
		require.NoError(t, tx.ReleaseSavepoint(sp1)) // releases both sp1 and sp2
		require.NoError(t, tx.Commit())
	})

	// --- savepoint-1.4.2 + 1.4.3 (lines 52-63) ---
