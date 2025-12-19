package vivf

import (
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/vecf"
)

// On-disk record formats for the IVF-SQ namespaces (little-endian). Mirrors the
// conventions of internal/vindex/codec.go. Namespaces (prefix + suffix):
//
//	:meta  fixed key "m"            -> index parameters + counters
//	:cb    "coarse"                 -> coarse centroids (raw float32 blob)
//	:cell  listID(be32)‖label(be32) -> int8 record of the vector (the inverted lists)
//	:vec   (empty)                  -> kept so earlier releases, which require it, open the index
//	:lbl   label(be32)              -> docID
//	:doc   docID                    -> label(le32) + cells
//
// The layout is byte-for-byte the one every earlier release wrote for IVF-SQ
// (the removed IVF-PQ layout used :vec as its re-rank store): a file this code
// writes to stays readable by them (multiprocess, mixed versions).
const (
	nsMeta = ":meta"
	nsCB   = ":cb"
	nsCell = ":cell"
	nsVec  = ":vec"
	nsLbl  = ":lbl"
	nsDoc  = ":doc"
)

var (
	metaKey   = []byte("m")
	coarseKey = []byte("coarse")
)

const metaVersion = 1

// meta is the single :meta record. The record keeps the slots of the removed
// IVF-PQ layout (subquantizer count, precomputed-table budget, int8 flag) so
// the build id stays at its offset and earlier releases keep reading it; the
// layout flag that follows them is what tells the two layouts apart (see
// decodeMeta).
type meta struct {
	dim       int
	nlist     int
	pqM       int  // reserved subquantizer count: earlier releases divide by it at open, so never 0
	assign    int  // closure factor used at build (informational)
	nprobe    int  // default cells to scan at search
	normalize bool // cosine: vectors stored/queried unit-normalized
	nextLabel uint32
	count     int64

	// Drift tracking (cheap, maintained incrementally): centroid quality decays as
	// the data distribution shifts away from the build-time centroids. reconBase is
	// the mean squared residual norm (‖x−nearestCentroid‖²) over the build set;
	// driftSum/driftN accumulate the same for inserts since the last build, so
	// (driftSum/driftN)/reconBase is how much worse new data fits the centroids.
