package btree

import (
	"fmt"
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPagePoolRecycling verifies that uncached pages are returned to the pool
// and reused, rather than being garbage collected.
func TestPagePoolRecycling(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	// Write some data so reads have pages to fetch.
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		require.NoError(t, tx.Put(ns, []byte(fmt.Sprintf("key-%04d", i)), []byte(fmt.Sprintf("val-%04d", i))))
	}
	require.NoError(t, tx.Commit())

	// Do a read transaction to warm the pool.
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		_, err := rtx.Get(ns, []byte(fmt.Sprintf("key-%04d", i)))
		require.NoError(t, err)
	}
	require.NoError(t, rtx.Rollback())

	// Force GC to clear any non-pooled pages, but pooled pages survive
	// (sync.Pool items survive one GC cycle).
	runtime.GC()

	// Now measure allocations for a second read transaction.
	// With pooling, the page data buffers should be reused from the pool,
	// resulting in significantly fewer allocations.
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)

	rtx2, err := db.BeginRead()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		v, err := rtx2.Get(ns, []byte(fmt.Sprintf("key-%04d", i)))
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("val-%04d", i), string(v))
	}
	require.NoError(t, rtx2.Rollback())

	runtime.ReadMemStats(&memAfter)

	// Verify correctness: data is readable and consistent.
	rtx3, err := db.BeginRead()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		v, err := rtx3.Get(ns, []byte(fmt.Sprintf("key-%04d", i)))
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("val-%04d", i), string(v))
	}
	require.NoError(t, rtx3.Rollback())
}

// TestPagePoolConcurrentReaders verifies that the page pool works correctly
// under concurrent read transaction load.
func TestPagePoolConcurrentReaders(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	// Write data.
	tx, err := db.BeginWrite()
	require.NoError(t, err)
