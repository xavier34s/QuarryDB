/*
Ported from SQLite: savepoint2.test, savepoint6.test, savepoint7.test
Sources:
  - test/savepoint2.test
  - test/savepoint6.test
  - test/savepoint7.test

Test scenario:
savepoint7-3.*: Tests savepoint rollback with large (~804-byte) values at

	page_size=1024, exercising overflow page handling during savepoint rollback.
	Loop i=248..253, each iteration: begin write, insert i rows of ~804 bytes,
	savepoint, insert more, rollback savepoint, verify count=i, integrity check.
	Based on ticket https://sqlite.org/src/tktview/7f7f8026eda387d544b (segfault
	in in-memory journal logic triggered by tricky SAVEPOINT combinations).

savepoint6-1.2: Tests a 3-level nested savepoint pattern: insert 44 keys,

	savepoint one, insert+delete, savepoint two, savepoint three, insert,
	rollback three, rollback two, release one, verify count=44.

savepoint2-nested: 20-iteration nested savepoint stress test. Each iteration

	creates 3 nested savepoints with mutations between each, rolls back
	inner/outer savepoints, and verifies state is correctly restored at each step.

Deviations from original:
  - savepoint7-3.*: Namespace created before BEGIN transaction (our API does not
    support DDL rollback via savepoints). Original creates table inside BEGIN.
    PRAGMA temp_store=MEMORY skipped (not applicable).
  - savepoint6-1.2: PRAGMA incremental_vacuum skipped (no-op in our system).
    Schema uses auto_vacuum + unique/secondary indexes in original; adapted to
    plain namespace. Value sizes adapted from x_to_y() (250-500 char random
    strings) to fixed 300-byte values.
  - savepoint6-1.1: Skipped — requires auto_vacuum + unique indexes + secondary indexes.
  - savepoint6 stress loop: Skipped — requires auto_vacuum, INSERT OR REPLACE,
    incremental_vacuum, unique indexes.
  - savepoint2: Mutations adapted from random SQL expressions (random()%10,
    md5sum, randstr) to deterministic patterns. State verification uses full
    key-value snapshot comparison instead of md5sum signature. Alternating
    BEGIN wrapping (every other iteration in original) is preserved.
  - savepoint2-$ii.7: Skipped — wal_check_journal_mode (always WAL).
  - savepoint4 (all): Skipped — crash simulation (crashsql) + fault injection.
  - savepoint5 (all): Skipped — DDL rollback inside savepoints.
  - savepoint7-1.*, 2.*: Skipped — DDL in savepoints, multi-table cursor abort semantics.
*/
package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Port of savepoint7-3.$i (lines 103-129 in savepoint7.test)
// Original: For each i in 248..253, opens fresh db with page_size=1024,
// inserts i rows with ~804-byte values (printf('%04d%.800c',x,'*')),
// savepoint, inserts i more rows, rollback, verifies count=i, then
// nested savepoint twoB with 10 more inserts, rollback, release, commit.
// Tests overflow page handling during savepoint rollback.
func TestSqlite_Savepoint7_3(t *testing.T) {
	for i := 248; i <= 253; i++ {
		t.Run(fmt.Sprintf("i=%d", i), func(t *testing.T) {
			db := tempDBWithPageSize(t, 1024)

			// DEVIATION: CREATE TABLE t1 is inside BEGIN in original.
			// We create the namespace before the main transaction since our
			// savepoints do not support DDL rollback.
			tx, err := db.BeginWrite()
			require.NoError(t, err)
			_, err = tx.CreateNamespace("t1")
			require.NoError(t, err)
			require.NoError(t, tx.Commit())

			// BEGIN
			tx, err = db.BeginWrite()
			require.NoError(t, err)
			ns, err := db.getNamespaceLocked("t1")
			require.NoError(t, err)

			// INSERT INTO t1(x,y) SELECT x*10, printf('%04d%.800c',x,'*') FROM c
			// where c generates 1..i
			for x := 1; x <= i; x++ {
				key := binary.BigEndian.AppendUint32(nil, uint32(x*10))
				// printf('%04d%.800c',x,'*') produces 4 digits + 800 '*' = 804 bytes
				val := make([]byte, 804)
				copy(val, []byte(fmt.Sprintf("%04d", x)))
				for j := 4; j < 804; j++ {
					val[j] = '*'
				}
				require.NoError(t, tx.Put(ns, key, val))
			}

			// SAVEPOINT one
			spOne, err := tx.Savepoint()
			require.NoError(t, err)

			// SELECT count(*) FROM t1 -> expect i
			count, err := tx.Count(ns)
			require.NoError(t, err)
			require.Equal(t, i, count, "count after initial insert")

			// INSERT INTO t1(x,y) SELECT x*10+1, printf('%04d%.800c',x,'*') FROM c
			// where c generates 1..i
			for x := 1; x <= i; x++ {
				key := binary.BigEndian.AppendUint32(nil, uint32(x*10+1))
				val := make([]byte, 804)
				copy(val, []byte(fmt.Sprintf("%04d", x)))
				for j := 4; j < 804; j++ {
					val[j] = '*'
				}
				require.NoError(t, tx.Put(ns, key, val))
			}

			// ROLLBACK TO one -> undoes the second batch of inserts
			require.NoError(t, tx.RollbackToSavepoint(spOne))

			// SELECT count(*) FROM t1 -> expect i
			count, err = tx.Count(ns)
			require.NoError(t, err)
			require.Equal(t, i, count, "count after rollback to one")

			// SAVEPOINT twoB
			spTwoB, err := tx.Savepoint()
			require.NoError(t, err)

			// INSERT INTO t1(x,y) SELECT x*10+2, printf('%04d%.800c',x,'*') FROM c
			// where c generates 1..10
			for x := 1; x <= 10; x++ {
				key := binary.BigEndian.AppendUint32(nil, uint32(x*10+2))
				val := make([]byte, 804)
				copy(val, []byte(fmt.Sprintf("%04d", x)))
				for j := 4; j < 804; j++ {
					val[j] = '*'
				}
				require.NoError(t, tx.Put(ns, key, val))
			}

			// ROLLBACK TO twoB -> undoes the 10 inserts
			require.NoError(t, tx.RollbackToSavepoint(spTwoB))

