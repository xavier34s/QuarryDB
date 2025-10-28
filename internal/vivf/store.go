package vivf

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// Candidate is one search result: the document id and its distance to the query
// (cosine distance for a normalized index, L2 otherwise). Smaller is closer.
type Candidate struct {
	DocID    []byte
	Distance float32
}

// StoreParams configures a btree-resident IVF-SQ index.
type StoreParams struct {
	Dim       int
	NList     int
	Assign    int  // closure factor: each vector placed in its Assign nearest cells
	NProbe    int  // default cells scanned per search
	Normalize bool // cosine: store/query unit-normalized vectors
	KMeansPP  bool
	Seed      int64
}

func (p *StoreParams) withDefaults() {
	if p.Assign < 1 {
		p.Assign = 1
	}
	if p.NProbe < 1 {
		p.NProbe = 16
	}
}

// StoreIndex is a btree-resident IVF-SQ index: vectors are partitioned into
// nlist coarse cells and each is stored as an int8 scalar-quantized full vector
// under its cell(s), scanned directly with exact int8 distance. It owns no
// vector state beyond the coarse centroids (read once into RAM at open); the
// inverted lists and label maps live in btree namespaces and are read at the tx
// snapshot — so it is MVCC-consistent and multiprocess-safe, like internal/vindex.
type StoreIndex struct {
	vmeta, vcb, vcell, vvec, vlbl, vdoc *btree.Namespace
	// build is the identity of the build this object was opened for or
	// made by (meta.build).
	build uint64

	dim, nlist, nprobe, assign int
	normalize                  bool

	// byteDist enables the SIMD float×byte distance on the read path: cell
	// records are scored straight from their stored bytes (no dequant). Set
	// when a byte kernel is available for this CPU.
	byteDist bool

	metaRoot uint32

	// coarse is the RAM-resident centroid table, held as ONE flat, contiguous
	// float32 view of its :cb blob (an arena) rather than nested slices: opening
	// an index aliases the blob with zero extra allocation, and the hot loops
	// read it contiguously. Row c is coarseRow(c).
	coarse []float32 // nlist·dim

	searchers sync.Pool // *searcher — reusable per-query scratch (alloc-free search)
}

// cand is one scanned candidate: a label and its exact distance.
type cand struct {
	label uint32
	dist  float32
}

// cellDist pairs a coarse cell index with the query's distance to its centroid.
type cellDist struct {
	idx  int
	dist float32
}

// searcher holds all per-query scratch so a search allocates nothing beyond its
// result. Pooled on the index and reused across queries.
type searcher struct {
	normBuf []float32
	cd      []cellDist
	cells   []int
	cands   []cand
	dedup   u32fmap // label -> best distance, map-free with O(1) reset
	docOff  [][2]int
	vbufF32 []float32 // reused dequant target for a cell record (scalar path)
	dbuf    []byte    // reused :lbl (docID) read buffer

	// byteDist mirrors StoreIndex.byteDist for this (read-only) search; qsum=Σq
	// and qnorm2=‖q‖² are the per-query terms of the offset-binary byte distance.
	byteDist bool
	qsum     float32
	qnorm2   float32
}

// coarseRow returns coarse centroid c (a view into the flat coarse arena).
func (ix *StoreIndex) coarseRow(c int) []float32 {
	return ix.coarse[c*ix.dim : (c+1)*ix.dim]
}

// nearestCellsInto fills out with the n coarse cells nearest (L2) to q, reusing
// the scratch slice. The flat-coarse cell finder for both search and build/insert.
func (ix *StoreIndex) nearestCellsInto(q []float32, n int, scratch *[]cellDist, out []int) []int {
	cd := *scratch
	if cap(cd) < ix.nlist {
		cd = make([]cellDist, ix.nlist)
	} else {
		cd = cd[:ix.nlist]
	}
	for c := 0; c < ix.nlist; c++ {
		cd[c] = cellDist{c, simd.Distance(q, ix.coarseRow(c))}
	}
	slices.SortFunc(cd, func(a, b cellDist) int { return cmpF32(a.dist, b.dist) })
	if n > ix.nlist {
		n = ix.nlist
	}
	out = out[:0]
	for i := 0; i < n; i++ {
		out = append(out, cd[i].idx)
	}
	*scratch = cd
	return out
}

// nearestCells is the allocating form of nearestCellsInto for the build/insert
// paths (not hot — one assignment per vector).
func (ix *StoreIndex) nearestCells(q []float32, n int) []int {
	var cd []cellDist
	return ix.nearestCellsInto(q, n, &cd, nil)
}

func (ix *StoreIndex) getSearcher() *searcher {
	if v := ix.searchers.Get(); v != nil {
		return v.(*searcher)
	}
	return &searcher{}
}

func (ix *StoreIndex) putSearcher(s *searcher) { ix.searchers.Put(s) }

func storeNsNames(prefix string) [6]string {
	return [6]string{prefix + nsMeta, prefix + nsCB, prefix + nsCell, prefix + nsVec, prefix + nsLbl, prefix + nsDoc}
}

// DropNamespaces deletes every btree namespace backing an IVF index.
func DropNamespaces(wtx *btree.WriteTx, prefix string) error {
	for _, name := range storeNsNames(prefix) {
		if err := wtx.DeleteNamespace(name); err != nil && !errors.Is(err, btree.ErrNamespaceNotFound) {
			return err
		}
	}
	return nil
}

// BulkBuild trains the coarse quantizer on (ids, vecs) and writes the whole index
// in one pass: centroids to :cb, per-cell int8 vectors to :cell, and the
// label↔docID maps. ids[i] is the document id for vecs[i].
func BulkBuild(wtx *btree.WriteTx, prefix string, p StoreParams, ids [][]byte, vecs [][]float32) (*StoreIndex, error) {
	if p.Dim <= 0 {
		return nil, fmt.Errorf("vivf: dim %d must be positive", p.Dim)
	}
	if len(vecs) == 0 {
		// k-means needs at least one point; an IVF store cannot exist without
		// trained centroids. (Rebuild handles the emptied-index case itself by
		// keeping the previous centroids.)
		return nil, fmt.Errorf("vivf: cannot build from an empty vector set")
	}
	p.withDefaults()
	ix := &StoreIndex{dim: p.Dim, nlist: p.NList, nprobe: p.NProbe, assign: p.Assign, normalize: p.Normalize}
	ix.byteDist = simd.AcceleratedFloatByte()

	names := storeNsNames(prefix)
	ns := make([]*btree.Namespace, len(names))
	for i, name := range names {
		n, err := ensureNS(wtx, name)
		if err != nil {
			return nil, err
		}
		ns[i] = n
	}
	ix.vmeta, ix.vcb, ix.vcell, ix.vvec, ix.vlbl, ix.vdoc = ns[0], ns[1], ns[2], ns[3], ns[4], ns[5]

	// Normalize a working copy (cosine -> unit vectors). The unit vectors land in
	// one contiguous arena (one allocation + better locality) instead of a fresh
	// slice per vector; norm[i] is a view into it.
	norm := make([][]float32, len(vecs))
	if p.Normalize {
		arena := make([]float32, len(vecs)*p.Dim)
		for i, v := range vecs {
			norm[i] = normalizeInto(arena[i*p.Dim:(i+1)*p.Dim:(i+1)*p.Dim], v)
		}
	} else {
		copy(norm, vecs)
	}

	// Train the coarse quantizer. The centroids are persisted and then held as
	// the flat view of that blob (same layout the reader gets), so there is one
	// representation, not two.
	coarseN := kmeans(norm, p.NList, 15, p.Seed, p.KMeansPP)
	coarseBlob := encodeCentroids(coarseN)
	if err := wtx.Put(ix.vcb, coarseKey, coarseBlob); err != nil {
		return nil, err
	}
	ix.coarse = bytesAsF32(coarseBlob, ix.nlist*ix.dim)

	// Place each vector: its int8 record under each of its cells. label == build
	// order (dense 0..n-1). Accumulate the primary-cell reconstruction error to
	// seed the drift baseline.
	var keyBuf, recBuf []byte
	var reconSum float64
	r := make([]float32, ix.dim)
	var cellScratch []cellDist // reused across vectors (was a fresh nlist-slice per call)
	var cellsOut []int
	for i, x := range norm {
		label := uint32(i)
