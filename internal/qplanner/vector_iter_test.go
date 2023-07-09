package qplanner

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// vectorTestDB builds a data namespace with n docs {"id":i,"p":i%3} keyed by
// the encoded id, plus a Search stub returning the given candidates.
func vectorTestDB(t *testing.T, n int) (*btree.ReadTx, *btree.Namespace, func(int) []byte) {
	t.Helper()
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := wtx.CreateNamespace("data")
	require.NoError(t, err)
	idOf := func(i int) []byte { return anyenc.AppendAnyValue(nil, i) }
	a := &anyenc.Arena{}
	for i := 0; i < n; i++ {
		a.Reset()
		obj := a.NewObject()
		obj.Set("id", a.NewNumberInt(i))
		obj.Set("p", a.NewNumberInt(i%3))
		require.NoError(t, wtx.Put(ns, idOf(i), obj.MarshalTo(nil)))
	}
	require.NoError(t, wtx.Commit())
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	t.Cleanup(func() { _ = rtx.Rollback() })
	return rtx, ns, idOf
}

func knnSpec(idOf func(int) []byte, k int, cands ...int) *VectorQuerySpec {
	return &VectorQuerySpec{
		Query:          []float32{1},
		K:              k,
		Ef:             len(cands),
		IndexName:      "emb",
		TotallyOrdered: true,
		Search: func(tx *btree.ReadTx, q []float32, ef int) ([]VectorCandidate, error) {
			out := make([]VectorCandidate, 0, len(cands))
			for rank, id := range cands {
				out = append(out, VectorCandidate{DocId: idOf(id), Distance: float32(rank) / 10})
			}
			return out, nil
		},
	}
