package vivf

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

// shiftAll returns a copy of vecs with delta added to every component (moves them
// far from the original space → high reconstruction error against frozen centroids).
func shiftAll(vecs [][]float32, delta float32) [][]float32 {
	out := make([][]float32, len(vecs))
	for i, v := range vecs {
		c := make([]float32, len(v))
		for d := range v {
			c[d] = v[d] + delta
		}
		out[i] = c
	}
	return out
}

func driftScore(t *testing.T, db *btree.DB) float64 {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ix, err := OpenTx(rtx, "ivf")
	require.NoError(t, err)
	s, err := ix.DriftScore(rtx)
	require.NoError(t, err)
	return s
}

func recallAt(t *testing.T, db *btree.DB, queries, all [][]float32, k int) float64 {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	ix, err := OpenTx(rtx, "ivf")
	require.NoError(t, err)
	var sum float64
	for _, q := range queries {
		truth := bruteTopK(all, q, k) // L2 oracle over the full set
		tset := make(map[int]bool, k)
		for _, idx := range truth {
			tset[idx] = true
		}
		cands, err := ix.SearchCandidates(rtx, q, 10*k)
		require.NoError(t, err)
