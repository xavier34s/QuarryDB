package vindex

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

// TestBulkBuildTiming compares BulkBuild vs the per-insert build at scale,
// file-backed (realistic). Skipped in -short.
func TestBulkBuildTiming(t *testing.T) {
	if testing.Short() {
		t.Skip("timing")
	}
	const (
		n   = 20000
		dim = 128
	)
	const seed = int64(1)
	vecs := randVecs(n, dim, 7)
	ids := make([][]byte, n)
	for i := range ids {
		ids[i] = docID(i)
	}
	params := Params{Dim: dim, Metric: Cosine, EfSearch: 64, Quantization: QuantInt8}

	// Per-insert build (batched 2000/tx), file-backed.
	d1 := filepath.Join(t.TempDir(), "ins.db")
	db1, err := btree.Open(d1, btree.Options{})
	require.NoError(t, err)
	wtx, err := db1.BeginWrite()
	require.NoError(t, err)
	ix1, err := Create(wtx, "vix", params, seed)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
	tIns := time.Now()
	wtx, err = db1.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		require.NoError(t, ix1.Insert(wtx, ids[i], vecs[i]))
		if (i+1)%2000 == 0 {
			require.NoError(t, wtx.Commit())
			wtx, err = db1.BeginWrite()
			require.NoError(t, err)
		}
	}
	require.NoError(t, wtx.Commit())
	insDur := time.Since(tIns)
	_ = db1.Close()

	// Bulk build, file-backed.
	d2 := filepath.Join(t.TempDir(), "bulk.db")
	db2, err := btree.Open(d2, btree.Options{})
	require.NoError(t, err)
	tBulk := time.Now()
	wtx, err = db2.BeginWrite()
	require.NoError(t, err)
	_, err = BulkBuild(wtx, "vix", params, seed, ids, vecs)
	require.NoError(t, err)
	require.NoError(t, wtx.Commit())
	bulkDur := time.Since(tBulk)
	_ = db2.Close()

	t.Logf("per-insert: %s (%.0f/s)   bulk: %s (%.0f/s)   speedup %.1fx",
		insDur.Round(time.Millisecond), float64(n)/insDur.Seconds(),
		bulkDur.Round(time.Millisecond), float64(n)/bulkDur.Seconds(),
		insDur.Seconds()/bulkDur.Seconds())
}
