package btree

import (
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCacheStressConcurrentReaderAndSpillingWriter tests the shared pcache
// behavior when a writer is actively spilling dirty pages while readers
// are accessing the same pages. It uses a very small CacheSize to force
// frequent spills.
func TestCacheStressConcurrentReaderAndSpillingWriter(t *testing.T) {
	// Small cache to force frequent pagerStress
	opts := Options{
		CacheSize: 10,
		PageSize:  4096,
	}
	db, err := testOpen(t, t.TempDir()+"/stress.db", opts)
	require.NoError(t, err)
	defer db.Close()

	// 1. Prepare data that spans multiple pages
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, db.CreateNamespace(tx, "test"))
	ns, err := tx.GetNamespace("test")
	require.NoError(t, err)

	const numKeys = 200 // Enough to fill many pages
	for i := 0; i < numKeys; i++ {
		key := []byte(fmt.Sprintf("key-%05d", i))
		val := []byte(fmt.Sprintf("val-%05d", i))
		require.NoError(t, tx.Put(ns, key, val))
	}
	require.NoError(t, tx.Commit())

	// 2. Start readers that continuously scan
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var readErrors atomic.Int64
	var cacheMisses atomic.Int64

	const numReaders = 5
	for r := 0; r < numReaders; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
