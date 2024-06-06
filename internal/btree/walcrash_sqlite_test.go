/*
Ported from SQLite: walcrash.test, pager1.test, wal6.test
Sources:

	test/walcrash.test
	test/pager1.test
	test/wal6.test

Test scenario:
Ten WAL crash recovery, pager edge case, and MVCC tests:
  - walcrash-1: Basic crash recovery -- insert 3 rows, rawClose, reopen, verify,
    insert 2 more, rawClose, reopen, verify.
  - walcrash-2: Same crash recovery pattern with different key/value data
    (simulates PRIMARY KEY table in original).
  - walcrash-4: Crash recovery with page_size=1024, verify specific key lookup.
  - walcrash-5: Insert 32 rows of 900-byte blobs, checkpoint, insert 3 more,
    rawClose, verify count.
  - walcrash-6: Insert 32 rows of 900-byte blobs, checkpoint, insert 4 rows of
    9000-byte overflow blobs, rawClose, verify count.
  - walcrash-7: Various page sizes, insert, checkpoint, insert more, checkpoint
    again, rawClose, verify.
  - pager1-20.3: WAL commit with small cache_size=10, insert 32 rows of 800 bytes.
  - pager1-25.1/25.2: Savepoint rollback of namespace creation.
  - pager1-38: Open garbage file, expect error.
  - wal6-2: MVCC snapshot isolation -- reader sees old snapshot while writer commits.

Deviations from original:
  - walcrash-1 through 7: Original uses `crashsql` to crash at random delay points
    via a special VFS. We use rawClose(db) to simulate crash (no checkpoint on close).
    Since rawClose is deterministic, we run 3 iterations instead of the original's 100.
  - walcrash-4: Original specifies blocksize=4096 for crashsql (irrelevant to our sim).
  - walcrash-5: Original inserts rows individually (auto-commit). We batch inserts
    into groups of 4 per transaction for efficiency.
  - walcrash-7: Original crashes DURING checkpoint. We checkpoint then rawClose,
    which is not exactly the same but tests the recovery path.
  - pager1-20.3: Original uses recursive_select Tcl proc to force cache population
    during write. We use a cursor scan within the write transaction.
  - pager1-25.1/25.2: Original uses SAVEPOINT as transaction boundary (25.2).
    Our API requires BeginWrite + Savepoint, so both tests are structurally similar.
  - pager1-38: Original tests sqlite3_errmsg. We test Open() returning error.
  - wal6-2: Original tests SQLITE_BUSY_SNAPSHOT (reader-to-writer upgrade).
    Our API doesn't support tx upgrades; we test core MVCC isolation instead.
*/
package btree

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --------------------------------------------------------------------------
// walcrash-1: Basic crash recovery
// --------------------------------------------------------------------------

// Port of walcrash-1.$i (lines 39-72 in walcrash.test)
// Original: Create table t1(a,b), insert (1,1),(2,3),(3,6) maintaining
// sum(a)==max(b) invariant. crashsql, reopen, verify integrity. Then insert
// (4,10),(5,15), crash again, reopen, verify.
// DEVIATION: Uses rawClose instead of crashsql. Runs 3 iterations.
func TestSqlite_Walcrash_1(t *testing.T) {
	for i := 1; i <= 3; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")

			// Phase 1: Create DB, insert 3 rows
			db := openDBNoCleanup(t, path)
			tx, err := db.BeginWrite()
			require.NoError(t, err)
			ns, err := tx.CreateNamespace("t1")
			require.NoError(t, err)
			require.NoError(t, tx.Put(ns, intKey(1), intVal(1)))
			require.NoError(t, tx.Put(ns, intKey(2), intVal(3)))
			require.NoError(t, tx.Put(ns, intKey(3), intVal(6)))
			require.NoError(t, tx.Commit())

			// Simulate crash
			rawClose(db)

			// Reopen and verify
			db2 := openDBNoCleanup(t, path)

			count := countKeys(t, db2, "t1")
			assert.Equal(t, 3, count, "should recover 3 keys after crash")

			require.NoError(t, db2.IntegrityCheck())

			// Phase 2: Insert 2 more rows
			tx2, err := db2.BeginWrite()
			require.NoError(t, err)
			ns2, err := db2.getNamespaceLocked("t1")
			require.NoError(t, err)
			require.NoError(t, tx2.Put(ns2, intKey(4), intVal(10)))
			require.NoError(t, tx2.Put(ns2, intKey(5), intVal(15)))
			require.NoError(t, tx2.Commit())

			// Simulate crash again
			rawClose(db2)

			// Reopen and verify
			db3 := openDBNoCleanup(t, path)
			defer func() { _ = db3.Close() }()

			count = countKeys(t, db3, "t1")
			assert.Equal(t, 5, count, "should recover 5 keys after second crash")

			require.NoError(t, db3.IntegrityCheck())
		})
	}
}

// --------------------------------------------------------------------------
// walcrash-2: Crash recovery with different data
// --------------------------------------------------------------------------

// Port of walcrash-2.$i (lines 76-109 in walcrash.test)
// Original: Same as walcrash-1 but with a PRIMARY KEY table (index pages).
// Insert (1,2),(3,4),(5,9), crash, verify. Insert (6,15),(7,22), crash, verify.
// DEVIATION: Our keys are always primary keys. Different key/val data.
func TestSqlite_Walcrash_2(t *testing.T) {
	for i := 1; i <= 3; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")

			// Phase 1: Create DB, insert 3 rows
			db := openDBNoCleanup(t, path)
			tx, err := db.BeginWrite()
			require.NoError(t, err)
			ns, err := tx.CreateNamespace("t1")
			require.NoError(t, err)
			require.NoError(t, tx.Put(ns, intKey(1), intVal(2)))
			require.NoError(t, tx.Put(ns, intKey(3), intVal(4)))
			require.NoError(t, tx.Put(ns, intKey(5), intVal(9)))
			require.NoError(t, tx.Commit())

			rawClose(db)

			db2 := openDBNoCleanup(t, path)

			count := countKeys(t, db2, "t1")
			assert.Equal(t, 3, count, "should recover 3 keys after crash")
			require.NoError(t, db2.IntegrityCheck())

			// Phase 2: Insert 2 more rows
			tx2, err := db2.BeginWrite()
			require.NoError(t, err)
			ns2, err := db2.getNamespaceLocked("t1")
			require.NoError(t, err)
			require.NoError(t, tx2.Put(ns2, intKey(6), intVal(15)))
			require.NoError(t, tx2.Put(ns2, intKey(7), intVal(22)))
			require.NoError(t, tx2.Commit())

			rawClose(db2)

			db3 := openDBNoCleanup(t, path)
			defer func() { _ = db3.Close() }()

			count = countKeys(t, db3, "t1")
			assert.Equal(t, 5, count, "should recover 5 keys after second crash")
			require.NoError(t, db3.IntegrityCheck())
		})
	}
}

// --------------------------------------------------------------------------
// walcrash-4: Crash recovery, verify specific key
// --------------------------------------------------------------------------

// Port of walcrash-4.$i (lines 143-169 in walcrash.test)
// Original: page_size=1024, blocksize=4096 (crashsql param). Insert
// (1,2),(3,4), crash, reopen, verify key=1 returns value=2.
// DEVIATION: blocksize irrelevant. Uses DefaultOptions (page_size=4096).
func TestSqlite_Walcrash_4(t *testing.T) {
	for i := 1; i <= 3; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "test.db")

