package vector

import (
	"path/filepath"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openTestDB(t testing.TB, inMemory bool) *btree.DB {
	t.Helper()
	opts := btree.Options{InMemory: inMemory}
	path := ":memory:"
	if !inMemory {
		path = filepath.Join(t.TempDir(), "vec.db")
	}
	db, err := btree.Open(path, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestBtreeHNSWPersistAndReload(t *testing.T) {
	const (
		n   = 1500
		dim = 48
		k   = 10
	)
	vecs, keys := randVectors(n, dim, 11)
	queries, _ := randVectors(60, dim, 77)

	dir := t.TempDir()
	path := filepath.Join(dir, "vec.db")

	// ground truth
	brute := NewBrute(dim, L2)
	for i := range vecs {
		brute.Add(keys[i], vecs[i])
	}

	// Build, flush, close.
	var preReload [][]SearchResult
	{
		db, err := btree.Open(path, btree.Options{})
		require.NoError(t, err)
		idx, err := OpenBtreeHNSW(db, "emb", dim, L2)
		require.NoError(t, err)
		idx.SetEf(64)
		for i := range vecs {
			idx.Add(keys[i], vecs[i])
		}
		require.NoError(t, idx.Flush())
		require.Equal(t, n, idx.Len())
