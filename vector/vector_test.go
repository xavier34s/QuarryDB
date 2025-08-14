package vector

import (
	"math"
	"math/rand"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func randVectors(n, dim int, seed int64) ([][]float32, []uint64) {
	rng := rand.New(rand.NewSource(seed))
	vecs := make([][]float32, n)
	keys := make([]uint64, n)
	for i := range vecs {
		v := make([]float32, dim)
		for d := range v {
			v[d] = rng.Float32()*2 - 1
		}
		vecs[i] = v
		keys[i] = uint64(i + 1)
	}
	return vecs, keys
}

// recall@k of approx against the exact ground-truth set.
func recallAt(approx, truth []SearchResult) float64 {
	if len(truth) == 0 {
		return 1
	}
	want := make(map[uint64]bool, len(truth))
	for _, r := range truth {
		want[r.Key] = true
	}
	hit := 0
	for _, r := range approx {
		if want[r.Key] {
			hit++
		}
	}
	return float64(hit) / float64(len(truth))
}

func TestDistanceSIMDMatchesScalar(t *testing.T) {
	t.Logf("SIMD acceleration active: %v (CPU features via vek)", SIMD())
	rng := rand.New(rand.NewSource(1))
	for _, dim := range []int{1, 3, 8, 16, 128, 1536} {
		a := make([]float32, dim)
		b := make([]float32, dim)
		for i := range a {
