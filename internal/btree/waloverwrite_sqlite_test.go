/*
Ported from SQLite: waloverwrite.test
Source: test/waloverwrite.test

Test scenario:
Tests WAL frame overwriting behavior. When the same database page is written
multiple times within a transaction, SQLite can overwrite earlier WAL frames
for that page instead of always appending new frames. This keeps the WAL file
compact. The test creates ~50 pages of blob data, then within a transaction
updates each of 20 blobs 5 times. Despite 100 total updates, the WAL should
remain compact because pages are overwritten.

Tests also exercise savepoint rollback within a transaction: after committing
the updates, do a checkpoint, then within a new transaction update blobs,
take a savepoint, update 5 more times, rollback savepoint, commit. Verify
that recovery produces the correct data (savepoint-rolled-back changes are
absent).

The test runs twice: once with empty WAL at start (tn=1) and once with a
prior write in the WAL (tn=2: UPDATE t1 key=4 to randomblob(799)).

Deviations from original:
  - CREATE INDEX i1y ON t1(y): Skipped -- we have no secondary indexes. This means
    fewer pages are written to WAL per update (no index pages), so the WAL frame
    count will be smaller than SQLite's. The core behavior (savepoint rollback +
    recovery) is still tested.
  - PRAGMA cache_size=5: Adapted to Options{CacheSize: 5} on Open. Our cache
    eviction behavior may differ from SQLite's.
  - WAL frame count checks (1.$tn.2 and 1.$tn.7): Relaxed range to account for
    missing index pages. Check WAL has reasonable size rather than exact frame count.
  - File copy for recovery testing: Uses os.ReadFile/os.WriteFile to copy DB and WAL
    files while the DB is still open (matching the SQLite test pattern where the
    connection stays open during forcecopy).
  - SELECT sum(length(y)): Adapted to cursor scan summing value lengths.
  - DB handle is kept open across steps 2-6 and 7-10 to match SQLite's connection
    lifecycle. rawClose is used for step 7 close to preserve WAL state.
*/
package btree

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sumValueLengths scans all values in a namespace and returns the sum of their lengths.
func sumValueLengths(t *testing.T, db *DB, nsName string) int {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns, err := db.getNamespaceLocked(nsName)
	require.NoError(t, err)
	cur := rtx.NewCursor(ns)
	total := 0
	for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
		v, err := cur.Value()
		require.NoError(t, err)
		total += len(v)
	}
	return total
}

// randomBlob returns a slice of n bytes filled with random data.
func randomBlob(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// TestSqlite_WALOverwrite ports waloverwrite.test tests 1.$tn.0 through 1.$tn.10
// for tn=1 (empty WAL) and tn=2 (WAL with prior write).
func TestSqlite_WALOverwrite(t *testing.T) {
	for _, tc := range []struct {
		tn   int
		xtra bool // whether to do the extra UPDATE before the main loop
	}{
		{1, false},
		{2, true},
	} {
		t.Run(fmt.Sprintf("tn=%d", tc.tn), func(t *testing.T) {
			dir := t.TempDir()
