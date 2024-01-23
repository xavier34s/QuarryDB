package vindex

import (
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

func bulkRecall(t *testing.T, ix *Index, rtx *btree.ReadTx, vecs, queries [][]float32, k int) float64 {
	t.Helper()
	hit, tot := 0, 0
	for _, q := range queries {
		truth := bruteTopK(vecs, q, k)
		hits, err := ix.Search(rtx, q, k, 64)
		require.NoError(t, err)
		for _, h := range hits {
			if truth[string(h.DocID)] {
				hit++
			}
		}
		tot += k
	}
	return float64(hit) / float64(tot)
}

// TestBulkBuildParallelEquivalence: the parallel build yields a valid graph whose
// recall matches the per-insert build (not byte-identical — it depends on insertion
// interleaving), and is fully functional (search + incremental insert/delete).
func TestBulkBuildParallelEquivalence(t *testing.T) {
	const (
		n   = 3000
		dim = 32
		k   = 10
	)
	const seed = int64(1)
	vecs := randVecs(n, dim, 11)
	queries := randVecs(60, dim, 99)
	ids := make([][]byte, n)
	for i := range ids {
		ids[i] = docID(i)
	}
	params := Params{Dim: dim, Metric: L2, EfSearch: 64}

	// Per-insert reference recall.
	db1, ix1 := newTestIndex(t, dim, L2)
	insertAll(t, db1, ix1, vecs)
	rtx1, err := db1.BeginRead()
	require.NoError(t, err)
	defer rtx1.Rollback()
	refRecall := bulkRecall(t, ix1, rtx1, vecs, queries, k)

	// Parallel build.
	db2, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db2.Close() })
	wtx, err := db2.BeginWrite()
	require.NoError(t, err)
	ix2, err := BulkBuildParallel(wtx, "vix", params, seed, ids, vecs, 8)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())

	rtx2, err := db2.BeginRead()
	require.NoError(t, err)
	defer rtx2.Rollback()
	parRecall := bulkRecall(t, ix2, rtx2, vecs, queries, k)

	t.Logf("recall per-insert=%.3f parallel=%.3f", refRecall, parRecall)
	require.Greater(t, parRecall, 0.90, "parallel build recall too low")
	require.InDelta(t, refRecall, parRecall, 0.03, "parallel recall should match per-insert")

	// Incremental insert + delete after a parallel bulk build still work.
	more := randVecs(100, dim, 555)
	wtx, err = db2.BeginWrite()
	require.NoError(t, err)
	for i, v := range more {
		require.NoError(t, ix2.Insert(wtx, docID(n+i), v))
	}
	_, err = ix2.Delete(wtx, docID(0))
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
	rtx3, err := db2.BeginRead()
	require.NoError(t, err)
	defer rtx3.Rollback()
	hits, err := ix2.Search(rtx3, more[0], 1, 64)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	require.Equal(t, docID(n), hits[0].DocID)
}

// TestBulkBuildParallelRace builds with many workers + then searches concurrently,
// to be run under -race.
func TestBulkBuildParallelRace(t *testing.T) {
	const (
		n   = 2500
		dim = 24
	)
	vecs := randVecs(n, dim, 5)
	ids := make([][]byte, n)
	for i := range ids {
		ids[i] = docID(i)
	}
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	wtx, err := db.BeginWrite()
