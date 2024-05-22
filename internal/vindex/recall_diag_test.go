package vindex

import (
	"math/rand"
	"testing"

	"github.com/stretchr/testify/require"
)

// clusteredVecs generates n vectors drawn from `centers` Gaussian clusters — a
// stand-in for real embeddings, which have cluster structure (unlike uniform
// random vectors, which are nearly equidistant in high dim and intrinsically
// hard for ANN).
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
			v[d] = base[d] + float32(rng.NormFloat64())*0.1 // tight cluster
		}
		out[i] = v
	}
	return out
}

func recallAtEf(t *testing.T, db interface { /*unused*/
}, ix *Index, rtxVecs [][]float32, queries [][]float32, k, ef int, search func(q []float32, k, ef int) []string) float64 {
	var sum float64
	for _, q := range queries {
		truth := bruteTopK(rtxVecs, q, k)
		got := search(q, k, ef)
		hit := 0
		for _, id := range got {
			if truth[id] {
				hit++
			}
		}
		sum += float64(hit) / float64(k)
