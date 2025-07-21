package vindex

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newQuantIndex(t testing.TB, dim int, q Quantization) (*btree.DB, *Index) {
	t.Helper()
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ix, err := Create(wtx, "vix", Params{Dim: dim, Metric: Cosine, EfSearch: 64, Quantization: q}, 1)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
	return db, ix
}

func recallOf(t *testing.T, db *btree.DB, ix *Index, vecs, queries [][]float32, k int) float64 {
	t.Helper()
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer rtx.Rollback()
	var recall float64
	for _, q := range queries {
		truth := bruteTopK(vecs, q, k)
		hits, err := ix.Search(rtx, q, k, 128)
		require.NoError(t, err)
		hit := 0
		for _, h := range hits {
			if truth[string(h.DocID)] {
				hit++
			}
		}
		recall += float64(hit) / float64(k)
	}
	return recall / float64(len(queries))
}

func TestVindexQuantInt8(t *testing.T) {
	const (
		n   = 3000
