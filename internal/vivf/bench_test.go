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
