package btree

// Stress tests for concurrent reader/writer scenarios.
//
// quarrydb uses per-connection page caches (matching SQLite's model): the
// writer has its own writerCache, each reader gets a private cache from a pool.
// These tests exercise concurrent read/write flows including spill, rollback,
// and overflow reading.

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tempDBWithCacheSize creates a DB with custom CacheSize for stress testing.
func tempDBWithCacheSize(t *testing.T, cacheSize int) *DB {
	t.Helper()
	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "test.db"), Options{
		PageSize:              4096,
		CacheSize:             cacheSize,
		DisableAutoCheckpoint: true, // avoid checkpoint interference
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// tempDBWithCacheSizeInMem creates an InMemory DB with custom CacheSize.
func tempDBWithCacheSizeInMem(t *testing.T, cacheSize int) *DB {
	t.Helper()
	dir := t.TempDir()
	db, err := testOpen(t, filepath.Join(dir, "test.db"), Options{
		PageSize:              4096,
		CacheSize:             cacheSize,
		InMemory:              true,
		DisableAutoCheckpoint: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedData inserts n key-value pairs into namespace ns. Keys are 4-byte
// big-endian integers, values are valSize bytes with the key embedded.
func seedData(t *testing.T, db *DB, nsName string, n int, valSize int) *Namespace {
	t.Helper()
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace(nsName)
	require.NoError(t, err)
	for i := 1; i <= n; i++ {
		key := make([]byte, 4)
		binary.BigEndian.PutUint32(key, uint32(i))
		val := make([]byte, valSize)
		binary.BigEndian.PutUint32(val, uint32(i))
		require.NoError(t, tx.Put(ns, key, val))
	}
	tx.MarkDataChanged()
	require.NoError(t, tx.Commit())
	return ns
}

// writeUntilReaderProgress runs at least minRounds write rounds and keeps
// writing until progress() reports the reader goroutines have completed work.
// Without this, a writer running on the test goroutine can finish all its
// rounds before freshly spawned readers are ever scheduled (common on a
// loaded machine, deterministic with GOMAXPROCS=1), tripping the liveness
// assertions with zero reads. The cap turns genuine reader starvation into a
// clean failure instead of a test timeout.
func writeUntilReaderProgress(t *testing.T, minRounds int, progress func() int64, writeRound func(round int)) {
	t.Helper()
	maxRounds := minRounds + 1000
	for round := 0; round < minRounds || progress() == 0; round++ {
		require.Less(t, round, maxRounds, "readers made no progress")
		if round >= minRounds {
			// Rounds can be faster than the scheduler's preemption interval;
			// yield so starved readers actually get the processor.
			runtime.Gosched()
		}
		writeRound(round)
	}
}

// -------------------------------------------------------------------
// Flow 1: Reader cache hit during writer spill
//
// Reader calls getPageWriter, finds clean cached page, calls getLatest
// which returns a spill frame. latestFrame > walMaxFrame → reader drops
// the valid cached page and re-reads via readPageUncached.
//
// This tests correctness (reader sees committed data, not spilled data)
// and quantifies the unnecessary cache miss cost.
// -------------------------------------------------------------------

func TestSharedCache_ReaderCacheHitDuringWriterSpill(t *testing.T) {
	// Very small cache (15 pages) to force spill during writes.
	db := tempDBWithCacheSize(t, 15)

	// Seed 50 rows — enough to fill and overflow the small cache.
	ns := seedData(t, db, "test", 50, 100)

	// Start concurrent readers while the writer is spilling.
	var wg sync.WaitGroup
	var readerErrors atomic.Int64
	var readerReads atomic.Int64
	stopReaders := make(chan struct{})

	// Launch 4 reader goroutines
	for r := range 4 {
		wg.Add(1)
		go func(rid int) {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				rtx, err := db.BeginRead()
				if err != nil {
					continue // db closing
				}
				// Read all keys to exercise cache hits/misses
				for i := 1; i <= 50; i++ {
					key := make([]byte, 4)
					binary.BigEndian.PutUint32(key, uint32(i))
					val, err := rtx.Get(ns, key)
					if err != nil {
						readerErrors.Add(1)
						break
					}
					// Verify the value is consistent
					if len(val) < 4 {
						readerErrors.Add(1)
						break
					}
					got := binary.BigEndian.Uint32(val[:4])
					if got != uint32(i) {
						readerErrors.Add(1)
						break
					}
					readerReads.Add(1)
				}
				_ = rtx.Rollback()
			}
		}(r)
	}

	// Writer: update rows in a way that forces spill with the tiny cache.
	writeUntilReaderProgress(t, 10, func() int64 { return readerReads.Load() + readerErrors.Load() }, func(round int) {
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		for i := 1; i <= 50; i++ {
			key := make([]byte, 4)
			binary.BigEndian.PutUint32(key, uint32(i))
			val := make([]byte, 100)
			binary.BigEndian.PutUint32(val, uint32(i)) // keep consistent
			copy(val[4:], fmt.Sprintf("round-%d", round))
			require.NoError(t, tx.Put(ns, key, val))
		}
		tx.MarkDataChanged()
		require.NoError(t, tx.Commit())
	})

	close(stopReaders)
	wg.Wait()

	assert.Zero(t, readerErrors.Load(), "readers should never see inconsistent data during spill")
	assert.Greater(t, readerReads.Load(), int64(0), "readers should have completed some reads")
	t.Logf("reader reads: %d, reader errors: %d", readerReads.Load(), readerErrors.Load())
}

// -------------------------------------------------------------------
// Flow 2: Writer getWritablePage after spill+evict
//
// Page spilled (made clean), evicted from pcache, reader creates new
// cache entry for same pgno. Writer calls getWritablePage → should use
// its own writerCache entry, not the reader's cache entry.
// -------------------------------------------------------------------

func TestSharedCache_WriterGetWritablePageAfterSpillEvict(t *testing.T) {
	// Tiny cache to force spill and eviction
	db := tempDBWithCacheSize(t, 10)

	ns := seedData(t, db, "test", 30, 200)

	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	var readerErrors atomic.Int64

	// Concurrent readers creating cache entries
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				rtx, err := db.BeginRead()
				if err != nil {
					continue
				}
				for i := 1; i <= 30; i++ {
					key := make([]byte, 4)
					binary.BigEndian.PutUint32(key, uint32(i))
					_, err := rtx.Get(ns, key)
					if err != nil {
						readerErrors.Add(1)
						break
					}
				}
				_ = rtx.Rollback()
			}
		}()
	}

	// Writer: modify pages, causing spill + eviction, then re-acquire via getWritablePage
	for round := range 20 {
		tx, err := db.BeginWrite()
		require.NoError(t, err)

		// Create a savepoint to exercise savepoint copy-on-write during spill
		spID, err := tx.Savepoint()
		require.NoError(t, err)

		for i := 1; i <= 30; i++ {
			key := make([]byte, 4)
			binary.BigEndian.PutUint32(key, uint32(i))
			val := make([]byte, 200)
			binary.BigEndian.PutUint32(val, uint32(i))
			copy(val[4:], fmt.Sprintf("round-%d", round))
			require.NoError(t, tx.Put(ns, key, val))
		}

		require.NoError(t, tx.ReleaseSavepoint(spID))
		tx.MarkDataChanged()
		require.NoError(t, tx.Commit())
	}

	close(stopReaders)
	wg.Wait()
	assert.Zero(t, readerErrors.Load())

	// Verify final data integrity
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	for i := 1; i <= 30; i++ {
		key := make([]byte, 4)
		binary.BigEndian.PutUint32(key, uint32(i))
		val, err := rtx.Get(ns, key)
		require.NoError(t, err)
		got := binary.BigEndian.Uint32(val[:4])
		assert.Equal(t, uint32(i), got, "data corruption at key %d", i)
	}
	require.NoError(t, rtx.Rollback())
}

// -------------------------------------------------------------------
// Flow 3: Concurrent dirty flag observation
//
// Writer dirties pages while readers read via their private caches.
// Verify per-connection isolation prevents data races.
// -------------------------------------------------------------------

func TestSharedCache_ConcurrentDirtyFlagObservation(t *testing.T) {
	db := tempDBWithCacheSize(t, 20)
	ns := seedData(t, db, "test", 20, 50)

	var wg sync.WaitGroup
	var readerOK atomic.Int64
	stopReaders := make(chan struct{})

	// Reader goroutines that repeatedly fetch pages via readPageMVCC
