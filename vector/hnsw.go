package vector

import (
	"math"
	"math/rand"
	"slices"
)

// HNSW is a map-based, fully in-memory Hierarchical Navigable Small World
// graph. It is a close adaptation of github.com/coder/hnsw with the generic key
// fixed to uint64 and the distance function pluggable. Adjacency is stored as a
// map[uint64]*hnswNode per node, which makes deletes cheap but costs an
// allocation per node and chases pointers during search.
//
// This is the "pure in-memory, idiomatic Go" baseline that FlatHNSW is measured
// against.
type HNSW struct {
	// M is the maximum number of neighbours kept per node per layer.
	M int
	// Ml is the level-generation factor (layer i is ~Ml× the size of i-1).
	Ml float64
	// EfSearch is the size of the dynamic candidate list during search.
	EfSearch int

	dim  int
	dist DistanceFunc
	rng  *rand.Rand

	layers []*hnswLayer
}

type hnswNode struct {
	key       uint64
	vec       []float32
	neighbors map[uint64]*hnswNode
}

type hnswLayer struct {
	nodes map[uint64]*hnswNode
}

func (l *hnswLayer) entry() *hnswNode {
	for _, n := range l.nodes {
		return n
	}
	return nil
}

// NewHNSW builds an empty graph. seed makes level generation deterministic for
// reproducible benchmarks; pass 0 for a fixed default seed.
func NewHNSW(dim int, m Metric, seed int64) *HNSW {
	return &HNSW{
		M:        16,
		Ml:       0.25,
		EfSearch: 20,
		dim:      dim,
		dist:     m.DistanceFor(),
		rng:      rand.New(rand.NewSource(seed)),
	}
}

// Len returns the number of vectors in the base layer.
func (h *HNSW) Len() int {
	if len(h.layers) == 0 {
		return 0
	}
	return len(h.layers[0].nodes)
}

func maxLevel(ml float64, n int) int {
	if n == 0 {
		return 1
	}
	return int(math.Round(math.Log(float64(n))/math.Log(1/ml))) + 1
}

func (h *HNSW) randomLevel() int {
