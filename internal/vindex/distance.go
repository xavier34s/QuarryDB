// Package vindex implements a btree-resident HNSW vector index for quarrydb.
//
// Unlike the experimental top-level vector package (which keeps an in-memory
// arena), this index owns NO graph state: the HNSW graph lives entirely in btree
// namespaces and every operation runs against a transaction. That is what makes
// it correct across processes — a reader sees a consistent MVCC snapshot of the
// graph, a writer's mutations commit atomically with the document, and there is
// no per-process in-memory layer to invalidate or sync.
package vindex

import (
	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// Metric selects the distance measure. Smaller is closer for all of them.
type Metric uint8

const (
	L2 Metric = iota
	Cosine
	Dot
)

func (m Metric) String() string {
	switch m {
	case L2:
		return "l2"
	case Cosine:
		return "cosine"
	case Dot:
		return "dot"
	default:
		return "unknown"
	}
}

// DistanceFunc returns the distance between two equal-length vectors.
type DistanceFunc func(a, b []float32) float32

// DistanceFor returns the best distance function for the metric on this CPU —
