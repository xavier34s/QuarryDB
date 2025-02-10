package vivf

import (
	"math"
	"math/rand"
	"runtime"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// kmeans runs Lloyd's algorithm on data, returning k centroids. Assignment (the
// O(n·k·dim) cost) is parallelised across cores; centroid recomputation is a
// cheap single-threaded reduction. Empty clusters are reseeded to a random point
// so k centroids are always populated. When kpp is set, centroids are seeded
// with k-means++ (D² sampling) instead of random points.
func kmeans(data [][]float32, k, iters int, seed int64, kpp bool) (cents [][]float32) {
	n := len(data)
	dim := len(data[0])
	rng := rand.New(rand.NewSource(seed))

	if kpp {
		cents = kmeansppInit(data, k, rng)
	} else {
		cents = make([][]float32, k)
		perm := rng.Perm(n) // k distinct random points (repeats only if n < k)
		for i := 0; i < k; i++ {
			c := make([]float32, dim)
			copy(c, data[perm[i%n]])
			cents[i] = c
		}
	}

	assign := make([]int32, n)
	for it := 0; it < iters; it++ {
		assignNearest(data, cents, assign)

		// Recompute centroids as the mean of their members.
		sums := make([][]float64, k)
		for i := range sums {
			sums[i] = make([]float64, dim)
		}
		counts := make([]int, k)
		for i, x := range data {
			a := assign[i]
			counts[a]++
			s := sums[a]
			for d, v := range x {
				s[d] += float64(v)
			}
		}
		for c := 0; c < k; c++ {
			if counts[c] == 0 {
				// Empty cluster: reseed to a random point to keep k live centroids.
				copy(cents[c], data[rng.Intn(n)])
				continue
			}
			inv := 1.0 / float64(counts[c])
			dst, s := cents[c], sums[c]
