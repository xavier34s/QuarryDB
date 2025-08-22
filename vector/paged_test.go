package vector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

func TestPagedMatchesMemory(t *testing.T) {
	const (
		n   = 2000
		dim = 48
		k   = 10
	)
	vecs, keys := randVectors(n, dim, 17)
	queries, _ := randVectors(50, dim, 71)

	g := NewFlatHNSW(dim, L2, 1)
	g.EfSearch = 64
	for i := range vecs {
		g.Add(keys[i], vecs[i])
	}

	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	defer db.Close()
	p, err := BuildPagedFromFlat(g, db, "emb", L2)
	require.NoError(t, err)

	// Identical graph + identical vectors => identical results.
	for _, q := range queries {
		mem := g.Search(q, k)
		pag, err := p.Search(q, k)
		require.NoError(t, err)
		require.Equal(t, len(mem), len(pag))
		for j := range mem {
			require.Equal(t, mem[j].Key, pag[j].Key, "result mismatch")
			require.InDelta(t, mem[j].Distance, pag[j].Distance, 1e-4)
		}
	}
}

func TestPersistReloadParity(t *testing.T) {
	const (
		n   = 1500
		dim = 48
		k   = 10
	)
	vecs, keys := randVectors(n, dim, 23)
	queries, _ := randVectors(40, dim, 91)

	g := NewFlatHNSW(dim, L2, 1)
	g.EfSearch = 64
	for i := range vecs {
		g.Add(keys[i], vecs[i])
	}

	path := filepath.Join(t.TempDir(), "p.db")
	// build + persist, then close
	{
		db, err := btree.Open(path, btree.Options{})
