package vivf

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

// clusteredVecs draws n vectors from `centers` Gaussian clusters — a stand-in for
// real embeddings (which have cluster structure, unlike uniform-random vectors).
func clusteredVecs(n, dim, centers int, seed int64) [][]float32 {
	rng := rand.New(rand.NewSource(seed))
	cs := make([][]float32, centers)
	for c := range cs {
		v := make([]float32, dim)
		for d := range v {
			v[d] = rng.Float32()*2 - 1
		}
		cs[c] = v
	}
	out := make([][]float32, n)
	for i := range out {
		base := cs[rng.Intn(centers)]
		v := make([]float32, dim)
		for d := range v {
			v[d] = base[d] + float32(rng.NormFloat64())*0.1
		}
		out[i] = v
	}
	return out
}

func bid(i int) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(i+1))
	return b
}

func openMem(t testing.TB) *btree.DB {
	t.Helper()
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func buildStore(t testing.TB, db *btree.DB, p StoreParams, vecs [][]float32) {
	t.Helper()
	ids := make([][]byte, len(vecs))
	for i := range vecs {
		ids[i] = bid(i)
	}
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = BulkBuild(wtx, "ivf", p, ids, vecs)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
}

// TestStoreSmall exercises build -> search -> insert -> delete on a real
// in-memory btree with clustered synthetic data.
func TestStoreSmall(t *testing.T) {
	const (
		n   = 4000
		dim = 64
