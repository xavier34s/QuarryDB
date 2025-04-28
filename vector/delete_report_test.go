package vector

import (
	"testing"
	"time"
)

// TestTombstoneLatencyReport quantifies the research finding that tombstoned
// nodes are still traversed during search, so query latency and recall drift as
// the deleted fraction grows — until Compact removes them from navigation.
func TestTombstoneLatencyReport(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	const (
		n   = 20000
		dim = 64 // representative embedding-like regime; uniform-random 128d is a pathological HNSW case
		k   = 10
	)
	vecs, keys := randVectors(n, dim, 2024)
	queries, _ := randVectors(2000, dim, 7)

	g := NewFlatHNSW(dim, L2, 1)
	g.EfSearch = 64
	for i := range vecs {
		g.Add(keys[i], vecs[i])
	}

	timeSearch := func() (nsPerOp float64) {
		// warmup
		for i := 0; i < 200; i++ {
			g.Search(queries[i%len(queries)], k)
		}
		start := time.Now()
		const iters = 4000
		for i := 0; i < iters; i++ {
			g.Search(queries[i%len(queries)], k)
		}
		return float64(time.Since(start).Nanoseconds()) / iters
	}
	recallVs := func(live map[uint64]bool) float64 {
		brute := NewBrute(dim, L2)
		for i := range vecs {
			if live == nil || live[keys[i]] {
				brute.Add(keys[i], vecs[i])
			}
		}
		var r float64
		qn := 200
		for i := 0; i < qn; i++ {
			r += recallAt(g.Search(queries[i], k), brute.Search(queries[i], k))
		}
		return r / float64(qn)
	}

