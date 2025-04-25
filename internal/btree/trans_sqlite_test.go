/*
Ported from SQLite: trans.test, trans2.test, rollback2.test
Sources:

	test/trans.test
	test/trans2.test
	test/rollback2.test

Test scenario:
Tests transaction commit, rollback, and MVCC read isolation. Covers:
  - Snapshot isolation: a reader started before a write sees the old state
    even after the write commits (trans-3)
  - Rollback restores exact prior state after mass delete/insert (trans-7)
  - Repeated rollback stress with growing dataset (trans-9)
  - Rollback-then-commit cycle: rollback restores, re-commit persists (trans2)
  - MVCC: concurrent reader unaffected by writer rollback (rollback2)

Deviations from original:
  - trans-3: Uses a single DB handle instead of two separate sqlite3 connections.
    Namespaces replace tables. Our single-DB API shares dirty pages between
    concurrent read/write txs, so we test WAL-level MVCC (read tx sees old
    snapshot after writer commits) rather than cross-connection isolation
    (read tx during active writer).
  - trans-7: Uses full key-value snapshot comparison instead of md5sum().
    Skipped steps involving DDL (CREATE TABLE, DROP TABLE) rollback.
  - trans-9: Uses deterministic patterns (every Nth key) instead of random()%10.
    Uses Go math/rand for value generation instead of randstr().
  - trans2: Removed UNIQUE constraint and statement journal tests. Kept the
    core rollback/commit state verification pattern.
  - rollback2: Tests WAL-level MVCC (read tx started before write keeps old
    snapshot) and rollback preservation. Cannot test cross-connection isolation
    since our single-DB shares dirty pages (wal-3.2 pattern).
  - trans-1,2,4,5,6,8: Skipped — SQL syntax, DDL rollback, multi-process crash.
  - trans3 (all): Skipped — SQL statement abort semantics.
  - rollback (all): Skipped — ON CONFLICT ROLLBACK, journal recovery.
  - rollback2-2.2,3,4: Skipped — covered by savepoint tests + 2.1 adaptation.
*/
package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kvPair holds a key-value pair for snapshot comparison.
type kvPair struct {
	key   []byte
	value []byte
}

// snapshotNamespace returns all key-value pairs in a namespace via a read tx.
func snapshotNamespace(t *testing.T, db *DB, nsName string) []kvPair {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { require.NoError(t, rtx.Rollback()) }()
	ns, err := db.getNamespaceLocked(nsName)
	require.NoError(t, err)
	cur := rtx.NewCursor(ns)
	var pairs []kvPair
	for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
		k, kerr := cur.Key()
		require.NoError(t, kerr)
		v, verr := cur.Value()
		require.NoError(t, verr)
		pairs = append(pairs, kvPair{key: bytes.Clone(k), value: bytes.Clone(v)})
	}
	return pairs
}

// snapshotFromWriteTx returns all key-value pairs visible in the write tx.
func snapshotFromWriteTx(t *testing.T, tx *WriteTx, ns *Namespace) []kvPair {
	t.Helper()
	cur := tx.NewCursor(ns)
	var pairs []kvPair
	for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
		k, kerr := cur.Key()
		require.NoError(t, kerr)
		v, verr := cur.Value()
		require.NoError(t, verr)
		pairs = append(pairs, kvPair{key: bytes.Clone(k), value: bytes.Clone(v)})
	}
	return pairs
}

// requireSnapshotsEqual asserts two snapshots are exactly equal.
func requireSnapshotsEqual(t *testing.T, expected, actual []kvPair, msg string) {
	t.Helper()
	require.Equal(t, len(expected), len(actual), "%s: snapshot length mismatch", msg)
	for i := range expected {
		if !bytes.Equal(expected[i].key, actual[i].key) {
			t.Fatalf("%s: key mismatch at index %d: expected %x, got %x", msg, i, expected[i].key, actual[i].key)
		}
		if !bytes.Equal(expected[i].value, actual[i].value) {
			t.Fatalf("%s: value mismatch at index %d for key %x: expected len %d, got len %d",
				msg, i, expected[i].key, len(expected[i].value), len(actual[i].value))
		}
	}
}

// countKeysInReadTx counts keys in a namespace using an existing read tx.
func countKeysInReadTx(t *testing.T, rtx *ReadTx, ns *Namespace) int {
	t.Helper()
	cur := rtx.NewCursor(ns)
	count := 0
	for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
		count++
	}
	return count
}

// Port of trans-3.* (lines 106-197 in trans.test)
// Original: Tests MVCC read isolation. Opens two connections to the same database.
// While one has an active write transaction with uncommitted changes, the other
// still sees the old (pre-write) state. After commit, a new read sees updated data.
// DEVIATION: Original uses two separate sqlite3 connections for cross-connection
// MVCC isolation. Our single-DB API shares dirty pages, so a read tx started during
// an active write sees the writer's uncommitted changes. We test the WAL-level MVCC:
// a read tx started before a committed write still sees the pre-commit snapshot,
// while a new read tx after commit sees the updated data.
func TestSqlite_Trans_3_ReadIsolation(t *testing.T) {
	db := tempDB(t)

	// Setup: create namespaces "one" and "two"
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("one")
	require.NoError(t, err)
	_, err = tx.CreateNamespace("two")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert initial data: one={k1,k2,k3}, two={k01,k05,k10}
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	nsOne, err := db.getNamespaceLocked("one")
	require.NoError(t, err)
	nsTwo, err := db.getNamespaceLocked("two")
	require.NoError(t, err)
	require.NoError(t, tx.Put(nsOne, []byte("k1"), []byte("one")))
	require.NoError(t, tx.Put(nsOne, []byte("k2"), []byte("two")))
	require.NoError(t, tx.Put(nsOne, []byte("k3"), []byte("three")))
	require.NoError(t, tx.Put(nsTwo, []byte("k01"), []byte("I")))
	require.NoError(t, tx.Put(nsTwo, []byte("k05"), []byte("V")))
	require.NoError(t, tx.Put(nsTwo, []byte("k10"), []byte("X")))
	require.NoError(t, tx.Commit())

	// trans-3.3/3.4: Start a read tx -- snapshot sees initial state (3 keys each)
	rtx1, err := db.BeginRead()
	require.NoError(t, err)
	nsOneR, err := db.getNamespaceLocked("one")
	require.NoError(t, err)
	nsTwoR, err := db.getNamespaceLocked("two")
	require.NoError(t, err)

	count1 := countKeysInReadTx(t, rtx1, nsOneR)
	assert.Equal(t, 3, count1, "initial read: namespace 'one' should have 3 keys")
	count2 := countKeysInReadTx(t, rtx1, nsTwoR)
	assert.Equal(t, 3, count2, "initial read: namespace 'two' should have 3 keys")

	// trans-3.5 through 3.9: Write and commit new data
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	nsOne, err = db.getNamespaceLocked("one")
	require.NoError(t, err)
	nsTwo, err = db.getNamespaceLocked("two")
	require.NoError(t, err)
	require.NoError(t, tx.Put(nsOne, []byte("k4"), []byte("four")))
	require.NoError(t, tx.Put(nsTwo, []byte("k04"), []byte("IV")))
	require.NoError(t, tx.Commit())

	// trans-3.10/3.11: Old read tx STILL sees old data (WAL snapshot isolation)
	count1 = countKeysInReadTx(t, rtx1, nsOneR)
	assert.Equal(t, 3, count1, "after commit: old read tx should still see 3 keys in 'one'")
	count2 = countKeysInReadTx(t, rtx1, nsTwoR)
	assert.Equal(t, 3, count2, "after commit: old read tx should still see 3 keys in 'two'")

	// End old read tx
	require.NoError(t, rtx1.Rollback())

	// trans-3.12/3.13: New read tx sees updated data
	rtx2, err := db.BeginRead()
	require.NoError(t, err)
	nsOneR2, err := db.getNamespaceLocked("one")
