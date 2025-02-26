package vivf

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

// benchIndex builds a clustered index with the given metric in an in-memory
// btree, for the search and open benchmarks.
func benchIndex(b *testing.B, n, dim int, normalize bool) (*btree.DB, *btree.ReadTx, *StoreIndex, [][]float32) {
	b.Helper()
	vecs := clusteredVecs(n, dim, 100, 7)
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(b, err)
	b.Cleanup(func() { _ = db.Close() })
	ids := make([][]byte, n)
	for i := range vecs {
		ids[i] = bid(i)
	}
	wtx, err := db.BeginWrite()
	require.NoError(b, err)
	p := StoreParams{Dim: dim, NList: 256, Assign: 1, NProbe: 32, Normalize: normalize, KMeansPP: true, Seed: 1}
	_, err = BulkBuild(wtx, "ivf", p, ids, vecs)
	require.NoError(b, err)
	require.NoError(b, wtx.Commit())
	rtx, err := db.BeginRead()
	require.NoError(b, err)
	b.Cleanup(func() { _ = rtx.Rollback() })
	ix, err := OpenTx(rtx, "ivf")
	require.NoError(b, err)
	return db, rtx, ix, vecs
}

// BenchmarkSearchCandidates measures search throughput (the scanCells hot loop
// scores every probed-cell member by exact int8 distance) at dim768, for cosine
// and L2 — the path the byte kernel accelerates.
