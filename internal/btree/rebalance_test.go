package btree

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRebalanceEmptyPageRemoval(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	// Insert enough keys to create multi-level tree
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 500 {
		k := fmt.Appendf(nil, "key-%04d", i)
		v := fmt.Appendf(nil, "val-%04d", i)
		require.NoError(t, tx.Put(ns2, k, v))
	}
	require.NoError(t, tx.Commit())

	// Delete all keys from a specific range to empty leaf pages
	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns3, _ := db.getNamespaceLocked("data")
	for i := range 500 {
		k := fmt.Appendf(nil, "key-%04d", i)
		require.NoError(t, tx2.Delete(ns3, k))
	}
	require.NoError(t, tx2.Commit())

	// Tree should still be consistent (root page exists)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns4, _ := db.getNamespaceLocked("data")
	cur := rtx.NewCursor(ns4)
	require.NoError(t, cur.First())
	assert.False(t, cur.Valid()) // all deleted
	require.NoError(t, rtx.Rollback())

	// Freed pages should be in freelist
	assert.True(t, db.pager.header.TotalFreelistPgs > 0)
	_ = ns
}

func TestRebalanceRootCollapse(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")

	// Insert keys to create a multi-level tree
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 200 {
		k := fmt.Appendf(nil, "key-%04d", i)
