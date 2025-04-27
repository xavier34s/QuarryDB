package vector

import (
	"cmp"
	"slices"
)

// SearchResult is one hit returned by a search: the caller's key and its
// distance to the query (smaller = closer).
type SearchResult struct {
	Key      uint64
	Distance float32
}

// Brute is an exact k-NN index: it keeps every vector in one contiguous slab
// and scans all of them per query. It is O(n·dim) per search but always returns
// the true nearest neighbours, so it doubles as the ground truth for measuring
// the recall of the approximate (HNSW) indexes.
//
// The contiguous slab (vectors stored back-to-back in a single []float32) is
// the same arena layout used by FlatHNSW — it keeps distance kernels reading
// sequential memory and avoids one allocation per vector.
type Brute struct {
	dim     int
	dist    DistanceFunc
	keys    []uint64
	vectors []float32 // len == len(keys)*dim, row-major
}

