package vindex

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// Namespace suffixes appended to the index prefix.
const (
	nsMeta = ":meta" // single meta record
	nsVec  = ":vec"  // label -> raw vector            (immutable)
	nsAdj  = ":adj"  // label -> level+flags+neighbours (churns)
	nsDoc  = ":doc"  // docId -> label                 (delete/update by id)
	nsLbl  = ":lbl"  // label -> docId                 (resolve results)
)

// Params configure a freshly created index. Zero fields take defaults.
type Params struct {
	Dim            int
	M              int     // max neighbours on layers >= 1 (default 16)
	EfConstruction int     // candidate list at insert (default 200)
	EfSearch       int     // candidate list at query (default 64)
	Ml             float64 // level factor (default 0.25)
	Metric         Metric
	Quantization   Quantization
}

func (p *Params) withDefaults() {
	if p.M == 0 {
		p.M = 16
	}
	if p.EfConstruction == 0 {
		p.EfConstruction = 200
	}
	if p.EfSearch == 0 {
		p.EfSearch = 64
	}
	if p.Ml == 0 {
		p.Ml = 0.25
	}
}

// Hit is a search result.
type Hit struct {
	DocID    []byte
	Distance float32
}

// Index is a btree-resident HNSW. It holds no graph state — only the namespace
// handles, the (immutable) parameters, the distance function, and an RNG for
// level generation. Every operation reads/writes through the passed transaction.
type Index struct {
	vmeta, vvec, vadj, vdoc, vlbl *btree.Namespace
	// build is the identity of the build this object was opened for or
	// made by (meta.build).
	build uint64

	dim int
	m   int
	m0  int
	efC int
	efS int
	ml  float64

	dist DistanceFunc

	// distInt8 is the byte-kernel distance from a float32 query to a stored
	// offset-binary int8 record, for the dot-based metrics (Cosine, Dot). It uses
	// the SIMD float×byte kernel and skips dequantization. nil when not eligible
	// (non-int8 storage, L2 metric, or no SIMD byte kernel); callers then fall
	// back to decode+dist. scale/comps come from the record; qsum is the
	// precomputed Σ of the query components (the offset-binary correction term).
	distInt8 func(q []float32, scale float32, comps []byte, qsum float32) float32

	// vecCache enables the RAM vector tier (hybrid only): layer-0 vector reads are
	// served from RAM instead of the btree. vtier is created lazily.
	vtier    *vecTier
	vecCache bool

	quant Quantization

	// normalize is set for the Cosine metric: vectors are unit-normalized on write
	// and queries on read, so dist is the dot-product cosine kernel
	// (cosineDotDistance) — same distance values, cheaper than recomputing norms.
	normalize bool

	// hybrid enables the RAM layer-0 mirror on the read path (set by the caller
	// for VectorModeHybrid). l0pub holds the most recently built mirror and l0base
	// the immutable CSR base both are derived from, as lock-free CAS-to-newest
	// caches; a search only uses a mirror whose gen matches its snapshot. dirty is
	// the in-memory changelog the writer records to so reads can rebuild the mirror
	// incrementally; fullStreak counts consecutive full rebuilds for the thrash
	// valve. See mirror.go.
	hybrid     bool
	l0pub      atomic.Pointer[l0Mirror]
	l0base     atomic.Pointer[l0Base]
	dirty      *dirtyRing
	fullStreak atomic.Uint64

	// vcacheCap bounds the per-batch insert vector cache (lever 1), in vectors;
	// 0 disables it. RAM ceiling ≈ vcacheCap*dim*4 bytes per active write searcher.
	// See vecCache (vcache.go) and SetInsertCacheSize.
	vcacheCap int

	rngMu sync.Mutex
	rng   *rand.Rand

	// scratch pools per-operation searchers (heaps, visited set, vector and
	// adjacency buffers) so a steady-state Search/Insert reuses them instead of
	// allocating fresh every call. sync.Pool is safe under concurrent Search.
	scratch sync.Pool
}

// getSearcher returns a pooled searcher bound to rtx/query (or a fresh one).
func (ix *Index) getSearcher(rtx *btree.ReadTx, query []float32) *searcher {
	if s, ok := ix.scratch.Get().(*searcher); ok {
		s.rtx = rtx
		s.query = query
		return s
	}
	return ix.newSearcher(rtx, query)
}

func (ix *Index) putSearcher(s *searcher) {
	s.rtx = nil
