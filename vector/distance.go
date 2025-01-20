// Package vector is an experimental vector-search PROTOTYPE for quarrydb.
//
// Deprecated: this package is NOT the live vector engine and is not imported by
// quarrydb itself (only by cmd/vectorbench). The production vector index is
// internal/vindex (a btree-resident HNSW). This package is retained only as a
// benchmarking/recall reference and may be removed.
//
// It explores a few ways to land approximate nearest-neighbour (ANN) search on
// top of the embedded btree engine, using github.com/coder/hnsw as the
// algorithmic reference. Three index families are provided:
//
//   - Brute: exact flat scan (ground truth / recall baseline).
//   - HNSW:  map-based in-memory graph, a faithful port of coder/hnsw.
//   - FlatHNSW: an arena/SoA (struct-of-arrays) HNSW that keeps every vector in
//     one contiguous []float32 slab and every adjacency list in flat []uint32
//     slices — no per-node maps, no per-vector allocations. This is the variant
//     wired into the btree for persistence (see BtreeHNSW).
//
// Distance is computed with SIMD (AVX2/AVX-512 via github.com/viterin/vek,
// pure-Go assembly, no CGO — the same library coder/hnsw uses) with scalar and
// hand-unrolled fallbacks kept around purely so the benchmarks can quantify the
// SIMD win.
package vector

import (
	"math"

	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// Metric selects how the distance between two vectors is measured.
type Metric uint8

const (
	// L2 is the (squared-free) Euclidean distance. Smaller is closer.
	L2 Metric = iota
	// Cosine is 1 - cosine-similarity. Smaller is closer. Inputs need not be
	// normalised; the metric normalises internally.
	Cosine
	// Dot is the negated inner product (so that "smaller is closer" holds for
	// all metrics). Use with pre-normalised vectors for cosine-equivalent
	// ranking at lower cost.
	Dot
)

// DistanceFunc returns the distance between two equal-length vectors.
// Smaller means closer for every metric exposed here.
type DistanceFunc func(a, b []float32) float32

// SIMD reports whether a hand-written SIMD kernel was selected for this CPU.
// When false, the simd package transparently uses a pure-Go fallback.
func SIMD() bool { return simd.Accelerated() }

