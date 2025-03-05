package btree

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSeekKey_ExactMatch verifies that SeekKey returns the exact key when it exists.
func TestSeekKey_ExactMatch(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 10)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	for i := range 10 {
		want := fmt.Appendf(nil, "key-%04d", i)
		got, err := rtx.SeekKey(ns, want)
		require.NoError(t, err)
		assert.Equal(t, want, got, "exact match for key-%04d", i)
	}
}

// TestSeekKey_BetweenKeys verifies that SeekKey returns the next key when
// the prefix falls between two existing keys.
func TestSeekKey_BetweenKeys(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	// Insert even-numbered keys: key-00, key-02, key-04, ...
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 20; i += 2 {
		k := fmt.Appendf(nil, "key-%02d", i)
		require.NoError(t, tx.Put(ns, k, []byte("v")))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	// Seeking for key-03 should land on key-04.
	got, err := rtx.SeekKey(ns, []byte("key-03"))
	require.NoError(t, err)
	assert.Equal(t, []byte("key-04"), got)

	// Seeking for key-09 should land on key-10.
	got, err = rtx.SeekKey(ns, []byte("key-09"))
	require.NoError(t, err)
	assert.Equal(t, []byte("key-10"), got)
}

// TestSeekKey_BeforeAll verifies that seeking before all keys returns the first key.
func TestSeekKey_BeforeAll(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 100)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	got, err := rtx.SeekKey(ns, []byte("aaa"))
	require.NoError(t, err)
	assert.Equal(t, []byte("key-0000"), got)
}

// TestSeekKey_PastAll verifies that seeking past all keys returns ErrKeyNotFound.
// This exercises the rightmost-leaf fast path.
func TestSeekKey_PastAll(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	insertManyKeys(t, db, ns, 100)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	_, err = rtx.SeekKey(ns, []byte("zzz"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

// TestSeekKey_EmptyNamespace verifies that seeking in an empty tree returns ErrKeyNotFound.
func TestSeekKey_EmptyNamespace(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	_, err = rtx.SeekKey(ns, []byte("anything"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

// TestSeekKey_SingleKey tests all seek positions relative to a single-key tree.
func TestSeekKey_SingleKey(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("middle"), []byte("val")))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	// Exact.
	got, err := rtx.SeekKey(ns, []byte("middle"))
	require.NoError(t, err)
	assert.Equal(t, []byte("middle"), got)

	// Before.
	got, err = rtx.SeekKey(ns, []byte("aaa"))
	require.NoError(t, err)
	assert.Equal(t, []byte("middle"), got)

	// After.
	_, err = rtx.SeekKey(ns, []byte("zzz"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

// TestSeekKey_MultiLevel tests seeking in a tree deep enough to have interior pages,
// covering every key to verify correctness across page boundaries.
func TestSeekKey_MultiLevel(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	const n = 500
	insertManyKeys(t, db, ns, n)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	// Verify every existing key.
	for i := range n {
		want := fmt.Appendf(nil, "key-%04d", i)
		got, err := rtx.SeekKey(ns, want)
		require.NoError(t, err, "i=%d", i)
		assert.Equal(t, want, got)
	}

	// Past the last key.
	_, err = rtx.SeekKey(ns, []byte("key-9999"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

// TestSeekKey_CursorFallback exercises the seekKeyViaCursor path.
// This happens when a prefix lands past all keys on a non-rightmost leaf,
// requiring cross-page navigation to find the next key on the following leaf.
func TestSeekKey_CursorFallback(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	// Use 100-byte values to fill pages quickly: each cell ~110 bytes,
	// so each 4KB leaf holds ~35 cells. 200 keys per group => ~6 leaves each.
	// The gap between groups guarantees the fallback path fires.
	val := make([]byte, 100)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	// Group 1: a-0000 .. a-0199
	for i := range 200 {
		k := fmt.Appendf(nil, "a-%04d", i)
		require.NoError(t, tx.Put(ns, k, val))
	}
	// Group 2: c-0000 .. c-0199 (gap "b-*" between groups)
	for i := range 200 {
		k := fmt.Appendf(nil, "c-%04d", i)
		require.NoError(t, tx.Put(ns, k, val))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	// "b-0000" is after all "a-*" keys but before "c-*".
	// The last "a-*" leaf page doesn't contain any "c-*" keys,
	// so searchLeaf returns idx >= cellCount on a non-rightmost leaf.
	// AppendSeekKey must fall back to cursor and return "c-0000".
	got, err := rtx.SeekKey(ns, []byte("b-0000"))
	require.NoError(t, err)
	assert.Equal(t, []byte("c-0000"), got)

	// Also test a key in the gap after c-* but that's the rightmost leaf,
	// which should return ErrKeyNotFound via the fast path.
	_, err = rtx.SeekKey(ns, []byte("d-0000"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

// TestSeekKey_PastAllMultiLevel tests the rightmost fast path with a deeper tree.
func TestSeekKey_PastAllMultiLevel(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	const n = 1000
	insertManyKeys(t, db, ns, n)
	// Checkpoint to ensure reads come from the DB file, not WAL.
	require.NoError(t, db.Checkpoint(CheckpointFull))

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()

	_, err = rtx.SeekKey(ns, []byte("zzz"))
