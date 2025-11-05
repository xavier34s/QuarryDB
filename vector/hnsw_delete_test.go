package vector

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildFlatIdx(t testing.TB, n, dim int, seed int64) (*FlatHNSW, [][]float32, []uint64) {
	vecs, keys := randVectors(n, dim, seed)
	g := NewFlatHNSW(dim, L2, 1)
	g.EfSearch = 64
	for i := range vecs {
		g.Add(keys[i], vecs[i])
	}
	return g, vecs, keys
}

func TestDeleteExcludesFromResults(t *testing.T) {
	const dim = 32
	g, vecs, keys := buildFlatIdx(t, 1000, dim, 5)

	// self-query returns the point itself
	res := g.Search(vecs[100], 1)
	require.Len(t, res, 1)
	require.Equal(t, keys[100], res[0].Key)

	require.True(t, g.Delete(keys[100]))
	require.False(t, g.Delete(keys[100]), "double delete is a no-op")
	require.Equal(t, 999, g.Len())
	require.Equal(t, 1000, g.PhysicalLen(), "tombstone keeps the slot")

	// the deleted key must no longer appear, even for its own vector
	for _, r := range g.Search(vecs[100], 10) {
		assert.NotEqual(t, keys[100], r.Key, "deleted key leaked into results")
	}
}

func TestDeleteRecallHoldsThenCompact(t *testing.T) {
	const (
		n   = 3000
		dim = 48
		k   = 10
	)
