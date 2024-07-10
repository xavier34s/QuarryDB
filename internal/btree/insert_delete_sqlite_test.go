/*
Ported from SQLite: insert.test, delete.test, delete3.test, delete4.test, zeroblob.test
Source: test/delete.test, delete3.test, delete4.test, zeroblob.test

Test scenario:
Exercises bulk insert, selective delete, large-value overflow pages, rollback of
deletes, sequential vs random key insertion order, and boundary conditions on
value sizes. Covers B-tree freelist reuse, rebalancing during large deletes,
overflow page management, and transaction rollback correctness.

Deviations from original:
- All SQL WHERE-clause filtering replaced with explicit key enumeration or cursor scans
- delete3.test row count scaled from 524288 to 8192 for practical test time
- zeroblob tests adapted: SQL round-trip replaced with Put/Get key-value operations
- insert.test, insert2-5.test: Entirely OUT_OF_SCOPE (SQL syntax, triggers, constraints)
- delete2.test: OUT_OF_SCOPE (C API cursor lifecycle)
- delete_db.test: OUT_OF_SCOPE (file management API)
*/
package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// =============================================================================
// Test Group 1: Bulk Insert and Delete All (from delete.test section 5)
// =============================================================================

// Port of delete-5.* (lines ~100-150 in delete.test)
// Original: Insert 200 rows, delete all, verify empty, re-insert selectively.
func TestSqlite_InsertDelete_BulkInsertDeleteAll(t *testing.T) {
	db, _ := tempDBWithNS(t, "t1")

	// Insert 200 rows (keys 1..200, value = 4-byte key squared as uint32)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := binary.BigEndian.AppendUint32(nil, uint32(i*i))
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// Verify count = 200
	require.Equal(t, 200, countKeys(t, db, "t1"))

	// Delete ALL 200 keys
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns, key))
	}
	require.NoError(t, tx.Commit())

	// Verify count = 0
	require.Equal(t, 0, countKeys(t, db, "t1"))

	// IntegrityCheck
	require.NoError(t, db.IntegrityCheck())
}

// Port of delete-5.* selective delete patterns (delete.test)
// Original: Insert 200 rows, delete every 4th, then delete range >50, verify counts.
func TestSqlite_InsertDelete_BulkInsertSelectiveDelete(t *testing.T) {
	db, _ := tempDBWithNS(t, "t1")

	// Insert 200 rows
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := binary.BigEndian.AppendUint32(nil, uint32(i*i))
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// Delete every 4th row (keys 1, 5, 9, 13, ... = keys where (i-1)%4 == 0)
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 200; i += 4 {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns, key))
	}
	require.NoError(t, tx.Commit())

	// Verify count = 150 (200 - 50 deleted)
	require.Equal(t, 150, countKeys(t, db, "t1"))

	// Delete all rows where key > 50
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 51; i <= 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		// Some of these were already deleted; ignore ErrKeyNotFound
		err := tx.Delete(ns, key)
		if err != nil && err != ErrKeyNotFound {
			require.NoError(t, err)
		}
	}
	require.NoError(t, tx.Commit())

	// Count remaining: keys 1..50 minus every-4th in that range
	// Every 4th in 1..50: 1,5,9,13,17,21,25,29,33,37,41,45,49 = 13 keys deleted
	// Remaining = 50 - 13 = 37
	require.Equal(t, 37, countKeys(t, db, "t1"))

	// IntegrityCheck
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// Test Group 2: Large-Scale Multi-Namespace (from delete.test section 6)
// =============================================================================

// Port of delete-6.* (lines ~160-210 in delete.test)
// Original: Insert 3000 rows into two tables, delete subsets, verify counts.
func TestSqlite_InsertDelete_LargeScaleMultiNamespace(t *testing.T) {
	db := tempDB(t)

	// Create namespaces "t1" and "t2"
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t2")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert 3000 rows into "t1" (keys 1..3000, value = 8 zero bytes)
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns1, err := db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 3000; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns1, key, make([]byte, 8)))
	}
	require.NoError(t, tx.Commit())

	// Insert 3000 rows into "t2"
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns2, err := db.getNamespaceLocked("t2")
	require.NoError(t, err)
	for i := 1; i <= 3000; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Put(ns2, key, make([]byte, 8)))
	}
	require.NoError(t, tx.Commit())

	// Verify counts
	require.Equal(t, 3000, countKeys(t, db, "t1"))
	require.Equal(t, 3000, countKeys(t, db, "t2"))

	// Delete from "t1" all keys > 7
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns1, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 8; i <= 3000; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns1, key))
	}
	require.NoError(t, tx.Commit())

	// Verify remaining in "t1": keys 1..7
	require.Equal(t, 7, countKeys(t, db, "t1"))

	// Delete from "t2" all keys > 7
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns2, err = db.getNamespaceLocked("t2")
	require.NoError(t, err)
	for i := 8; i <= 3000; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns2, key))
	}
	require.NoError(t, tx.Commit())

	// Verify remaining in "t2": keys 1..7
	require.Equal(t, 7, countKeys(t, db, "t2"))

	// Delete ALL from "t1", verify empty
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns1, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	for i := 1; i <= 7; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns1, key))
	}
	require.NoError(t, tx.Commit())
	require.Equal(t, 0, countKeys(t, db, "t1"))

	// Insert key 2 into "t1", verify it exists
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns1, err = db.getNamespaceLocked("t1")
	require.NoError(t, err)
	key2 := binary.BigEndian.AppendUint32(nil, uint32(2))
	require.NoError(t, tx.Put(ns1, key2, make([]byte, 8)))
	require.NoError(t, tx.Commit())
	require.Equal(t, 1, countKeys(t, db, "t1"))

	// Delete ALL from "t2", verify empty
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns2, err = db.getNamespaceLocked("t2")
	require.NoError(t, err)
	for i := 1; i <= 7; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		require.NoError(t, tx.Delete(ns2, key))
	}
	require.NoError(t, tx.Commit())
	require.Equal(t, 0, countKeys(t, db, "t2"))

	// Insert key 2 into "t2", verify it exists
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	ns2, err = db.getNamespaceLocked("t2")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns2, key2, make([]byte, 8)))
	require.NoError(t, tx.Commit())
	require.Equal(t, 1, countKeys(t, db, "t2"))

	// IntegrityCheck
	require.NoError(t, db.IntegrityCheck())
}

// =============================================================================
// Test Group 3: Massive Insert, Delete Half (from delete3.test)
// =============================================================================

// Port of delete3-1.1 (lines 1-40 in delete3.test)
// Original: Exponential doubling insert to 524288 rows, delete even keys, verify half remain.
// DEVIATION: Scaled from 524288 to 8192 rows for practical test time.
func TestSqlite_InsertDelete_MassiveInsertDeleteHalf(t *testing.T) {
	db, _ := tempDBWithNS(t, "t1")

	// Insert keys 1..8192
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := db.getNamespaceLocked("t1")
