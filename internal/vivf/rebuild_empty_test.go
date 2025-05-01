package vivf

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Rebuild of an index whose documents were all deleted must not panic (kmeans
// on an empty set): it keeps the trained centroids, clears the data, and the
// store stays usable for searches and inserts.
func TestRebuildEmptiedIndex(t *testing.T) {
	const dim = 8
	vecs := clusteredVecs(50, dim, 4, 1)
	db := openMem(t)
	p := StoreParams{Dim: dim, NList: 4, Assign: 1, NProbe: 4, Seed: 1}
	buildStore(t, db, p, vecs)

	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ix, err := OpenTx(&wtx.ReadTx, "ivf")
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		_, err = ix.Delete(wtx, bid(i))
		require.NoError(t, err)
	}
