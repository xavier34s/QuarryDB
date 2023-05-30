package vector

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBtreeHNSWDeletePersist(t *testing.T) {
	const (
		n   = 1200
		dim = 32
		k   = 10
	)
	vecs, keys := randVectors(n, dim, 14)
	queries, _ := randVectors(40, dim, 88)

	db := openTestDB(t, true)
	idx, err := OpenBtreeHNSW(db, "emb", dim, L2)
	require.NoError(t, err)
	idx.SetEf(64)
	for i := range vecs {
		idx.Add(keys[i], vecs[i])
	}
	require.NoError(t, idx.Flush())

	// delete 25%
	del := make(map[uint64]bool)
	for i := 0; i < n/4; i++ {
		require.True(t, idx.Delete(keys[i]))
		del[keys[i]] = true
	}
	require.NoError(t, idx.Flush())
	require.Equal(t, n-len(del), idx.Len())

	pre := make([][]SearchResult, len(queries))
	for i, q := range queries {
		pre[i] = idx.Search(q, k)
		for _, r := range pre[i] {
			require.False(t, del[r.Key], "deleted key in results before reload")
