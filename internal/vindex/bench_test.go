package vindex

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

const (
	benchN   = 10000
	benchDim = 128
)

// buildBench builds an in-memory index of n vectors and returns the db + index.
func buildBench(b testing.TB, n, dim int) (*btree.DB, *Index, [][]float32) {
	b.Helper()
	vecs := randVecs(n, dim, 1)
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	if err != nil {
		b.Fatal(err)
	}
	wtx, err := db.BeginWrite()
	if err != nil {
		b.Fatal(err)
	}
	ix, err := Create(wtx, "vix", Params{Dim: dim, Metric: Cosine, EfSearch: 64}, 1)
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := ix.Insert(wtx, docID(i), vecs[i]); err != nil {
			b.Fatal(err)
		}
	}
	if err := wtx.Commit(); err != nil {
		b.Fatal(err)
	}
	return db, ix, vecs
}

// BenchmarkVindexSelectNeighbors isolates the Malkov neighbour-selection
// heuristic: a realistic ~efConstruction candidate set, selecting M0. It must be
// allocation-free (all scratch is reused on the pooled searcher).
func BenchmarkVindexSelectNeighbors(b *testing.B) {
	db, ix, _ := buildBench(b, benchN, benchDim)
	defer db.Close()
	rtx, err := db.BeginRead()
	if err != nil {
		b.Fatal(err)
	}
	defer rtx.Rollback()

	q := randVecs(1, benchDim, 5)[0]
	mt, err := ix.readMeta(rtx)
	if err != nil {
		b.Fatal(err)
	}
