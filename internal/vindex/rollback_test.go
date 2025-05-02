package vindex

import (
	"encoding/binary"
	"math/rand"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

func rbVec(rng *rand.Rand, dim int, base float32) []float32 {
	v := make([]float32, dim)
	for i := range v {
		v[i] = base + rng.Float32()
	}
	return v
}

func rbID(i int) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(i+1))
	return b
}

// A search inside a write tx must see the tx's own (uncommitted) inserts via
// direct btree reads — the hybrid RAM caches are bypassed on a writer's view.
func TestSearchInsideWriteTxSeesOwnInsert(t *testing.T) {
	const dim = 8
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	defer db.Close()

	rng := rand.New(rand.NewSource(7))
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ix, err := Create(wtx, "vix", Params{Dim: dim, Metric: L2, EfSearch: 64}, 1)
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		require.NoError(t, ix.Insert(wtx, rbID(i), rbVec(rng, dim, 10)))
	}
	require.NoError(t, wtx.Commit())

	wtx, err = db.BeginWrite()
	require.NoError(t, err)
	defer wtx.Rollback()
	vec := rbVec(rng, dim, -10)
	require.NoError(t, ix.Insert(wtx, rbID(999), vec))
	cands, err := ix.SearchCandidates(&wtx.ReadTx, vec, 10)
	require.NoError(t, err)
	require.NotEmpty(t, cands)
	require.Equal(t, rbID(999), cands[0].DocID, "in-tx search must see the tx's own insert")
}

// Hybrid-mode regression: a search inside a write tx that later rolls back must
// not feed the process-wide vector tier / l0 mirror with uncommitted labels or
// gens — a committed re-user of the same label would otherwise be served the
// rolled-back ghost vector forever.
func TestHybridRollbackDoesNotPoisonCaches(t *testing.T) {
	const dim = 8
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	defer db.Close()
