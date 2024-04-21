/*
Ported from SQLite: btree01.test
Source: test/btree01.test

Test scenario:
Exercises the b-tree balance() routine. Inserts rows with large blobs into
a 65536-byte page-size database, then shrinks and selectively expands values
to trigger rebalancing. Verifies integrity after each permutation.

Deviations from original:
- btree01-1.4: Conditional UPDATE (WHERE a%3==N) translated to loop with if-check
- btree01-2.1, btree01-2.2: Skipped — require WITHOUT ROWID and SQL JOINs
*/
package btree

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// Port of btree01-1.1 (lines 23-32 in btree01.test)
// Original: Insert 30 rows with 6500-byte blobs at page_size=65536,
// shrink all to 3000, expand row 2 to 64000, integrity check.
func TestSqlite_Btree01_1_1(t *testing.T) {
	db := tempDBWithPageSize(t, 65536)

	// CREATE TABLE t1 -> CreateNamespace
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// INSERT 30 rows with zeroblob(6500)
	putN(t, db, "t1", 30, 6500)

	// UPDATE t1 SET b=zeroblob(3000)
	updateAll(t, db, "t1", 30, 3000)

	// UPDATE t1 SET b=zeroblob(64000) WHERE a=2
	updateOne(t, db, "t1", 2, 64000)

	// PRAGMA integrity_check -> {ok}
	require.NoError(t, db.IntegrityCheck())
}

// Port of btree01-1.2.* (lines 38-50 in btree01.test)
// Original: Same as 1.1 but loops target row 1..30 (expand each row in turn).
func TestSqlite_Btree01_1_2(t *testing.T) {
	for i := 1; i <= 30; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			db := tempDBWithPageSize(t, 65536)
			stressRebalance(t, db, 30, 6500, 3000, 64000, i)
		})
	}
}

// Port of btree01-1.3.* (lines 51-63 in btree01.test)
// Original: Insert 6500, shrink to 2000, expand to 64000 for each target.
func TestSqlite_Btree01_1_3(t *testing.T) {
	for i := 1; i <= 30; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			db := tempDBWithPageSize(t, 65536)
			stressRebalance(t, db, 30, 6500, 2000, 64000, i)
		})
	}
}

