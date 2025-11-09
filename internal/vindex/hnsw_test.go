package vindex

import (
	"cmp"
	"encoding/binary"
	"math"
	"math/rand"
	"slices"
	"sync"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func randVecs(n, dim int, seed int64) [][]float32 {
	rng := rand.New(rand.NewSource(seed))
	v := make([][]float32, n)
	for i := range v {
		x := make([]float32, dim)
		for d := range x {
			x[d] = rng.Float32()*2 - 1
		}
		v[i] = x
	}
	return v
}

func docID(i int) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(i+1))
	return b
}

func l2(a, b []float32) float32 {
	var s float32
	for i := range a {
		d := a[i] - b[i]
		s += d * d
	}
	return float32(math.Sqrt(float64(s)))
}

func bruteTopK(vecs [][]float32, q []float32, k int) map[string]bool {
	type p struct {
		i int
		d float32
	}
	all := make([]p, len(vecs))
	for i := range vecs {
		all[i] = p{i, l2(q, vecs[i])}
	}
	slices.SortFunc(all, func(a, b p) int { return cmp.Compare(a.d, b.d) })
	out := map[string]bool{}
	for i := 0; i < k && i < len(all); i++ {
		out[string(docID(all[i].i))] = true
	}
	return out
}

func newTestIndex(t testing.TB, dim int, metric Metric) (*btree.DB, *Index) {
	t.Helper()
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ix, err := Create(wtx, "vix", Params{Dim: dim, Metric: metric, EfSearch: 64}, 1)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
	return db, ix
}

func insertAll(t testing.TB, db *btree.DB, ix *Index, vecs [][]float32) {
	t.Helper()
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	for i, v := range vecs {
		require.NoError(t, ix.Insert(wtx, docID(i), v))
	}
	require.NoError(t, wtx.Commit())
}

func TestVindexRecall(t *testing.T) {
	const (
		n   = 2000
		dim = 32
		k   = 10
