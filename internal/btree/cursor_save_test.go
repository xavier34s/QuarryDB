package btree

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// cursor_save_test.go — a write transaction's cursor across the writes of
// its transaction: saved before the tree changes under it, restored by its
// next move or read (saveAllCursors / restoreCursorPosition, btree.c:806,
// 896). The expected sequence is SQLite's: Next yields the smallest key
// greater than the key the cursor stood on, Previous the largest key
// smaller, over the keys the tree holds at the time of the move.

func saveKey(i int) []byte { return fmt.Appendf(nil, "key-%06d", i) }

// saveTree is a committed multi-level tree of n keys key-000000..key-n-1
// and a write transaction on it.
func saveTree(t *testing.T, n int) (*DB, *Namespace, *WriteTx) {
	t.Helper()
	db, ns := buildMultiLevelTree(t, n)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	t.Cleanup(func() {
		if !tx.closed {
			_ = tx.Rollback()
		}
	})
	return db, ns, tx
}

func cursorKeyIs(t *testing.T, c *Cursor, want []byte) {
	t.Helper()
	require.True(t, c.Valid())
	k, err := c.Key()
	require.NoError(t, err)
	require.Equal(t, string(want), string(k))
}

// drain walks the cursor forward to the end and returns the keys it yields,
// starting with the one it stands on.
func drain(t *testing.T, c *Cursor) []string {
	t.Helper()
	var got []string
	// A saved cursor is restored by its first move or read: the first key
	// is the one it stands on, or its successor when that one is gone.
	require.NoError(t, c.restored())
	if c.state == cursorSkipNext {
		require.NoError(t, c.Next())
	}
	for c.Valid() {
		k, err := c.Key()
		require.NoError(t, err)
		got = append(got, string(k))
		require.NoError(t, c.Next())
	}
	return got
}

func wantKeys(from, to int) []string {
	var w []string
	for i := from; i < to; i++ {
		w = append(w, string(saveKey(i)))
	}
	return w
}

// A cursor on a single-leaf root survives the insert that splits the root
// in place (splitRoot turns the pinned leaf into an interior page): the
// scan goes on with every key, the inserted ones included.
func TestCursorSave_RootLeafSplitUnderCursor(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := 0; i < 8; i++ {
		require.NoError(t, tx.Put(ns, saveKey(i), []byte("v")))
	}
	cur := tx.NewCursor(ns)
	defer cur.Close()
	require.NoError(t, cur.First())
	require.Len(t, cur.stack, 1, "the tree must be one root leaf")

	for i := 8; i < 200; i++ {
		require.NoError(t, tx.Put(ns, saveKey(i), bytes.Repeat([]byte("v"), 40)))
	}
	require.Equal(t, cursorRequireSeek, cur.state)
	require.Empty(t, cur.stack, "a saved cursor pins no page")

	require.Equal(t, wantKeys(0, 200), drain(t, cur))
	require.NoError(t, cur.Next(), "an exhausted cursor stays exhausted")
	require.False(t, cur.Valid())
}

// The entry the cursor stands on is deleted: Next yields its successor
// without stepping over it, Previous its predecessor.
func TestCursorSave_DeleteCurrent(t *testing.T) {
	t.Run("forward", func(t *testing.T) {
		_, ns, tx := saveTree(t, 2000)
		cur := tx.NewCursor(ns)
		defer cur.Close()
		require.NoError(t, cur.Seek(saveKey(1000)))
		require.NoError(t, tx.Delete(ns, saveKey(1000)))
		require.NoError(t, cur.Next())
		cursorKeyIs(t, cur, saveKey(1001))
		require.Equal(t, wantKeys(1001, 2000), drain(t, cur))
	})
	t.Run("reverse", func(t *testing.T) {
		_, ns, tx := saveTree(t, 2000)
		cur := tx.NewCursor(ns)
		defer cur.Close()
		require.NoError(t, cur.Seek(saveKey(1000)))
		require.NoError(t, tx.Delete(ns, saveKey(1000)))
		require.NoError(t, cur.Previous())
		cursorKeyIs(t, cur, saveKey(999))
		require.NoError(t, cur.Previous())
		cursorKeyIs(t, cur, saveKey(998))
	})
	t.Run("forwardThenBack", func(t *testing.T) {
		_, ns, tx := saveTree(t, 2000)
		cur := tx.NewCursor(ns)
		defer cur.Close()
		require.NoError(t, cur.Seek(saveKey(1000)))
		require.NoError(t, tx.Delete(ns, saveKey(1000)))
		require.NoError(t, cur.Next())
		cursorKeyIs(t, cur, saveKey(1001))
		require.NoError(t, cur.Previous())
		cursorKeyIs(t, cur, saveKey(999))
	})
}

// The last entry, which the cursor stands on, is deleted: the restored
// cursor stands on the new last entry, before its saved key. Previous
// yields it without stepping; Next finds nothing after it.
func TestCursorSave_DeleteLast(t *testing.T) {
	t.Run("previous", func(t *testing.T) {
		_, ns, tx := saveTree(t, 2000)
		cur := tx.NewCursor(ns)
		defer cur.Close()
		require.NoError(t, cur.Last())
		require.NoError(t, tx.Delete(ns, saveKey(1999)))
