package vector

import (
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// TestMDDataset is the realistic-scale capstone: 50–100k topic-clustered
// markdown-document embeddings (see mddata.go), run through the in-memory arena,
// the paged (Option B) index, and the route-in-RAM/rerank hybrid.
func TestMDDataset(t *testing.T) {
	if testing.Short() {
		t.Skip("realistic dataset is large; skipped in -short")
	}
	const (
		n   = 75000 // bump to 100000 for the top of the range
		dim = 768   // representative doc-embedding width (e5/bge-base class)
		k   = 10
	)

	t0 := time.Now()
	vecs, ids, _, avgBytes := GenMDDataset(n, dim, 2024)
	queries, _, _, _ := GenMDDataset(2000, dim, 7) // held-out, same distribution
	t.Logf("generated %d markdown docs (avg %.0f bytes/doc) + embedded dim=%d in %s",
		n, avgBytes, dim, time.Since(t0).Round(time.Millisecond))
	t.Logf("raw vectors: %d x %d x 4 = %.1f MiB; markdown corpus ~%.0f MiB",
		n, dim, float64(n*dim*4)/(1<<20), float64(n)*avgBytes/(1<<20))

	tb := time.Now()
	g := NewFlatHNSW(dim, Cosine, 1)
	g.EfSearch = 64
	for i := range vecs {
		g.Add(ids[i], vecs[i])
	}
	t.Logf("build flat HNSW (in-mem): %s  (%.0f docs/s)", time.Since(tb).Round(time.Millisecond), float64(n)/time.Since(tb).Seconds())

	const qRecall = 200
	brute := NewBrute(dim, Cosine)
	for i := range vecs {
		brute.Add(ids[i], vecs[i])
	}
	truth := make([][]SearchResult, qRecall)
	for i := 0; i < qRecall; i++ {
		truth[i] = brute.Search(queries[i], k)
	}
	for _, ef := range []int{64, 128, 256} {
		g.EfSearch = ef
		var recall float64
		s := time.Now()
