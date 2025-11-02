package vector

import (
	"fmt"
	"math/rand"
	"runtime"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// ---------------------------------------------------------------------------
// Distance kernels: scalar vs hand-unrolled vs SIMD (vek/AVX).
// ---------------------------------------------------------------------------

func benchDistance(b *testing.B, dim int, fn DistanceFunc) {
	rng := rand.New(rand.NewSource(1))
	x := make([]float32, dim)
	y := make([]float32, dim)
	for i := range x {
		x[i], y[i] = rng.Float32(), rng.Float32()
	}
	b.ResetTimer()
	var sink float32
	for i := 0; i < b.N; i++ {
		sink += fn(x, y)
	}
	_ = sink
}

func BenchmarkDistance(b *testing.B) {
	for _, dim := range []int{128, 768, 1536} {
		b.Run(fmt.Sprintf("d%d/scalar", dim), func(b *testing.B) { benchDistance(b, dim, L2DistanceScalar) })
		b.Run(fmt.Sprintf("d%d/unrolled", dim), func(b *testing.B) { benchDistance(b, dim, L2DistanceUnrolled) })
		b.Run(fmt.Sprintf("d%d/simd", dim), func(b *testing.B) { benchDistance(b, dim, L2DistanceSIMD) })
	}
}

// ---------------------------------------------------------------------------
// Build throughput.
// ---------------------------------------------------------------------------

const (
	benchN   = 20000
	benchDim = 128
)

func benchData() ([][]float32, []uint64) { return randVectors(benchN, benchDim, 2024) }

func BenchmarkBuildMapHNSW(b *testing.B) {
	vecs, keys := benchData()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g := NewHNSW(benchDim, L2, 1)
		g.EfSearch = 64
		for j := range vecs {
			g.Add(keys[j], vecs[j])
		}
	}
}

func BenchmarkBuildFlatHNSW(b *testing.B) {
	vecs, keys := benchData()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		g := NewFlatHNSW(benchDim, L2, 1)
		for j := range vecs {
			g.Add(keys[j], vecs[j])
		}
	}
}

