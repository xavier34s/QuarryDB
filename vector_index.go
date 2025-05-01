package quarrydb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/anyenc/anyencutil"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/internal/vindex"
	"github.com/xavier34s/QuarryDB/v2/internal/vivf"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// vectorIndex wraps a btree-resident HNSW (internal/vindex) and bridges it to
// quarrydb documents: it extracts the embedding from the document's vector
// field and keys the graph by the document id. It mutates inside the collection
// write transaction, exactly like the range index's insertKeys/deleteKeys.
type vectorIndex struct {
	c            *collection
	info         IndexInfo
	fieldPath    []string
	dim          int
	compactRatio float64
	mode         VectorMode
	// unsupported marks an index the catalog describes in a removed mode
	// (VectorMode.isRemoved): an earlier version built it and nothing here can
	// read it. Its collection opens; the index is neither searched ($knn on its
	// field is ErrVectorIndexUnsupported) nor maintained by writes, Stats report
	// it, and DropIndex is the only way out.
	unsupported bool
	// ix is the btree-resident HNSW graph for btree/hybrid modes; it is nil for
	// brute-force mode (search scans the documents) and for IVF mode (which uses
	// ivf instead).
	ix *vindex.Index
	// ivf is the btree-resident IVF-SQ index for VectorModeIVFSQ; nil otherwise.
	ivf *vivf.StoreIndex

	// collName and catalogKey are the identity of the generation this handle
	// was built from, captured at construction (bindIdentity) and immutable:
	// the loader carries a handle over to another version only under the
	// same collection name (loadVectorIndexFor).
	collName   string
	catalogKey []byte
}

// isIVF reports whether this index uses the IVF backend.
func (vi *vectorIndex) isIVF() bool { return vi.mode.isIVF() }

func vectorIndexNsPrefix(collName, indexName string) string {
	return "vix:" + collName + ":" + indexName
}

// vectorIndexNsSuffixes is the union of namespace suffixes across the vector
// backends: HNSW uses :adj and :vec, IVF uses :cb and :cell plus an empty :vec
// (the removed IVF-PQ layout's re-rank store, kept so earlier releases open
// the index). Shared by the drop and rename sweeps so the lists can't drift.
var vectorIndexNsSuffixes = []string{":meta", ":vec", ":adj", ":doc", ":lbl", ":cb", ":cell"}

// dropVectorIndexNamespaces deletes all btree namespaces backing a vector index.
// It drops the union of HNSW and IVF suffixes so it works for either backend,
// the quarantined one included; absent namespaces are ignored.
func dropVectorIndexNamespaces(tx *btree.WriteTx, collName, indexName string) error {
	prefix := vectorIndexNsPrefix(collName, indexName)
	for _, suf := range vectorIndexNsSuffixes {
		if err := tx.DeleteNamespace(prefix + suf); err != nil && !errors.Is(err, btree.ErrNamespaceNotFound) {
			return err
		}
	}
	return nil
}

func validateVectorParams(p *VectorParams) error {
	if p == nil {
		return fmt.Errorf("vector index requires Vector params")
	}
	if p.Field == "" {
		return fmt.Errorf("vector index requires a Field")
	}
	if p.Dim <= 0 {
		return fmt.Errorf("vector index requires Dim > 0")
	}
	switch p.Mode {
	case VectorModeBTree, VectorModeHybrid, VectorModeBruteForce:
	case VectorModeIVFSQ:
		if p.Metric == VectorDot {
			// vivf has no dot-product ranking path: its distance surface is
			// L2, or cosine via unit-normalization (StoreParams.Normalize).
			// Accepting Dot here would silently rank by L2 — no error,
			// plausible neighbours, wrong order. Refuse until a real MIPS
			// path exists (dot-aware coarse assignment and scoring).
			return ErrVectorMetricUnsupported
		}
	case vectorModeIVFPQ:
		return fmt.Errorf("%w: mode %s; create the index in another mode", ErrVectorIndexUnsupported, p.Mode)
	default:
		return fmt.Errorf("vector index: unknown mode %d", p.Mode)
	}
	return nil
}

// ErrVectorMetricUnsupported is returned when an index declares a metric the
// selected mode cannot rank by. Validation runs on both create and open, so a
// persisted index with an unsupported combination fails loudly instead of
// silently ranking by the wrong metric.
var ErrVectorMetricUnsupported = errors.New("quarrydb: vector index: VectorDot is not supported by the IVF mode; use VectorModeBTree, VectorModeHybrid or VectorModeBruteForce, or the Cosine/L2 metrics")

// ErrVectorIndexUnsupported names a vector index mode this version no longer
// supports. Creating an index in it is refused. For an index the catalog
// already describes in it (an earlier version built it; no backend here can
// read it) the collection still opens and the index is quarantined: $knn on
// its field and CompactVectorIndex return this error, writes leave it
// untouched, VectorIndexStats.Unsupported reports it, EnsureIndex of the name
// in another mode wraps it into ErrIndexMismatch — until DropIndex removes
// it, after which the name can be created again in a supported mode. Drop it
// before an earlier release opens the file: that release would serve the
// index, which this one's writes no longer maintain.
var ErrVectorIndexUnsupported = errors.New("quarrydb: vector index: mode no longer supported")

// ivfNList resolves the coarse cell count: explicit NList, else ~4·√N clamped to
// [16, 65536] (FAISS sizing), with a points-per-centroid floor so tiny collections
// don't over-partition.
func ivfNList(p *VectorParams, n int) int {
	if p.NList > 0 {
		return p.NList
	}
	nl := min(max(4*int(math.Sqrt(float64(n))), 16), 65536)
	if minCells := n / 39; minCells >= 1 && nl > minCells {
		nl = minCells // keep ≥~39 training points per centroid (FAISS floor)
	}
	if n > 0 && nl > n {
		nl = n // can't have more cells than points
	}
	return max(nl, 1)
}

// ivfStoreParams builds the vivf build/open parameters from VectorParams.
func ivfStoreParams(p *VectorParams, n int) vivf.StoreParams {
	closure := max(p.Closure, 1)
	nprobe := p.NProbe
	if nprobe < 1 {
		nprobe = 16
	}
	return vivf.StoreParams{
		Dim:       p.Dim,
		NList:     ivfNList(p, n),
		Assign:    closure,
		NProbe:    nprobe,
		Normalize: p.Metric == VectorCosine,
		KMeansPP:  true,
	}
}

func newVectorIndexFromVindex(c *collection, info IndexInfo, ix *vindex.Index) *vectorIndex {
	return &vectorIndex{
		c:            c,
		info:         info,
		fieldPath:    strings.Split(info.Vector.Field, "."),
		dim:          info.Vector.Dim,
		mode:         info.Vector.Mode,
		compactRatio: info.Vector.CompactRatio,
		ix:           ix,
	}
}

func newVectorIndexFromIVF(c *collection, info IndexInfo, ivf *vivf.StoreIndex) *vectorIndex {
	return &vectorIndex{
		c:            c,
		info:         info,
		fieldPath:    strings.Split(info.Vector.Field, "."),
		dim:          info.Vector.Dim,
		mode:         info.Vector.Mode,
		compactRatio: info.Vector.CompactRatio, // IVF: drift threshold for auto-rebuild
		ivf:          ivf,
	}
}

// extractVector reads the embedding from a document, returning ok=false when the
// field is absent or not a numeric array (the document is simply not indexed).
func (vi *vectorIndex) extractVector(it item, buf []float32) ([]float32, bool) {
	v := it.Value().Get(vi.fieldPath...)
	if v == nil {
		return nil, false
	}
	// Packed vector type: zero-copy []float32 view, copied into buf (the parser
	// buffer it points into is reused after this call).
	if v.Type() == anyenc.TypeVectorF32 {
		vec, err := v.VectorF32()
		if err != nil || len(vec) != vi.dim {
			return nil, false
		}
		return append(buf[:0], vec...), true
	}
	if v.Type() != anyenc.TypeArray {
		return nil, false
	}
	arr, err := v.Array()
	if err != nil || len(arr) != vi.dim {
		return nil, false
	}
	buf = buf[:0]
	for _, e := range arr {
		if e.Type() != anyenc.TypeNumber {
			return nil, false
		}
		buf = append(buf, float32(e.GetFloat64()))
	}
	return buf, true
}

// insert indexes the document's vector (no-op if the field is absent/invalid).
// Brute-force mode keeps no index, so there is nothing to maintain.
func (vi *vectorIndex) insert(tx *btree.WriteTx, it item, vbuf []float32) error {
	if vi.isIVF() {
		if vi.ivf == nil {
			return nil
		}
		vec, ok := vi.extractVector(it, vbuf)
		if !ok {
			return nil
		}
		return vi.ivf.Insert(tx, vi.c.appendId(nil, it.Value()), vec)
	}
	if vi.ix == nil {
		return nil
	}
	vec, ok := vi.extractVector(it, vbuf)
	if !ok {
		return nil
	}
	return vi.ix.Insert(tx, vi.c.appendId(nil, it.Value()), vec)
}

// delete removes the document's vector (no-op if it was never indexed).
func (vi *vectorIndex) delete(tx *btree.WriteTx, it item) error {
	if vi.isIVF() {
		if vi.ivf == nil {
			return nil
		}
		_, err := vi.ivf.Delete(tx, vi.c.appendId(nil, it.Value()))
		return err
	}
	if vi.ix == nil {
		return nil
	}
	_, err := vi.ix.Delete(tx, vi.c.appendId(nil, it.Value()))
	return err
}

// update reindexes only when the embedding changed: skip if equal, delete if the
// field went away, otherwise insert (which replaces the old node). This avoids
// re-inserting into the HNSW graph on every unrelated document update.
func (vi *vectorIndex) update(tx *btree.WriteTx, prevIt, it item) error {
	if vi.ix == nil && vi.ivf == nil {
		return nil
	}
	// Fast path: identical stored field → embedding unchanged, nothing to reindex.
	// anyencutil.Equal is a single bytes.Equal memcmp for the packed vector type and
	// alloc-free for arrays, so the common "document updated, embedding untouched"
	// case avoids both vector extractions below.
	newField := it.Value().Get(vi.fieldPath...)
	oldField := prevIt.Value().Get(vi.fieldPath...)
	if newField != nil && oldField != nil && anyencutil.Equal(newField, oldField) {
		return nil
	}
	newVec, newOk := vi.extractVector(it, nil)
	_, oldOk := vi.extractVector(prevIt, nil)
	if vi.isIVF() {
		switch {
		case newOk:
			return vi.ivf.Insert(tx, vi.c.appendId(nil, it.Value()), newVec) // Insert replaces
		case oldOk:
			_, err := vi.ivf.Delete(tx, vi.c.appendId(nil, it.Value()))
			return err
		}
		return nil
	}
	switch {
	case newOk:
		return vi.ix.Insert(tx, vi.c.appendId(nil, it.Value()), newVec)
	case oldOk:
		_, err := vi.ix.Delete(tx, vi.c.appendId(nil, it.Value()))
		return err
	}
	return nil
}

func (vi *vectorIndex) Info() IndexInfo { return vi.info }

// boundIn reports that the view of tx has the index of the collection
// collName at every root page this object was opened against — all of its
// namespaces, as the full-text loader checks (sameRoots): a drop and a
// recreate hand the freed pages out again, the :meta root alone can come
// back while the others moved. Brute-force indexes have no namespaces and
// are bound in any view that lists them.
func (vi *vectorIndex) boundIn(tx *btree.ReadTx, collName string) bool {
	if vi.ix == nil && vi.ivf == nil {
		return true
	}
	prefix := vectorIndexNsPrefix(collName, vi.info.Name)
	var (
		roots map[string]uint32
		build uint64
	)
	if vi.isIVF() {
		roots, build = vi.ivf.Roots(), vi.ivf.Build()
	} else {
		roots, build = vi.ix.Roots(), vi.ix.Build()
	}
	var meta *btree.Namespace
	for suffix, root := range roots {
		ns, err := tx.GetNamespace(prefix + suffix)
		if err != nil || ns.RootPage() != root {
			return false
		}
		if suffix == ":meta" {
			meta = ns
		}
	}
	// The build the view's meta names: a rebuild can put every namespace
	// back on its pages, and the object's RAM state — the hybrid tier, the
	// codebooks — belongs to the build it was opened for.
	var (
		viewBuild uint64
		err       error
	)
	if vi.isIVF() {
		viewBuild, err = vivf.BuildOf(tx, meta)
	} else {
		viewBuild, err = vindex.BuildOf(tx, meta)
	}
	return err == nil && viewBuild == build
}

// compact rebuilds the HNSW graph from its live vectors, reclaiming tombstones
// and superseded vectors, and returns a fresh *vectorIndex bound to the rebuilt
// namespaces (re-applying the mode's hybrid/vector-cache settings). Brute-force
// has no graph, so it is returned unchanged.
func (vi *vectorIndex) compact(tx *btree.WriteTx, collName string) (*vectorIndex, error) {
	if vi.isIVF() {
		// IVF has no tombstones to reclaim (deletes are physical); "compaction"
		// here means re-training the centroids from the live set to clear centroid
		// drift (RESEARCH_IVFPQ_BTREE.md §6). Recreates the namespaces, so the caller
		// MarkSchemaChanged (done by CompactVectorIndex) so peers reopen.
		ivf, err := vivf.Rebuild(tx, vectorIndexNsPrefix(collName, vi.info.Name))
		if err != nil {
			return nil, err
		}
		return newVectorIndexFromIVF(vi.c, vi.info, ivf), nil
	}
	if vi.ix == nil {
		return vi, nil
	}
	prefix := vectorIndexNsPrefix(collName, vi.info.Name)
	ix, err := vindex.Compact(tx, prefix, vectorIndexSeed(collName, vi.info.Name))
	if err != nil {
		return nil, err
	}
	hybrid := vi.info.Vector.Mode == VectorModeHybrid
	ix.SetHybrid(hybrid)
	ix.SetVectorCache(hybrid && vi.info.Vector.HybridCacheVectors)
	return newVectorIndexFromVindex(vi.c, vi.info, ix), nil
}

// overThreshold reports whether tombstones have reached compactRatio × live
// nodes (so an auto-compaction is due). Cheap: one meta read, no namespace walk.
func (vi *vectorIndex) overThreshold(tx *btree.ReadTx) (bool, error) {
	if vi.isIVF() {
		if vi.ivf == nil || vi.compactRatio <= 0 {
			return false, nil
		}
		score, err := vi.ivf.DriftScore(tx)
		if err != nil {
			return false, err
		}
		return score >= vi.compactRatio, nil
	}
	if vi.ix == nil || vi.compactRatio <= 0 {
		return false, nil
	}
	live, deleted, _, err := vi.ix.Counts(tx)
	if err != nil {
		return false, err
	}
	return deleted > 0 && float64(deleted) >= vi.compactRatio*float64(live), nil
}

// unsupportedSizes fills the size fields of a quarantined index's stats from
// its namespaces by suffix (the removed IVF-PQ layout: :vec re-rank store,
// :cell codes + :cb codebooks, :doc+:lbl, :meta), without decoding anything;
// absent namespaces count as empty.
func (vi *vectorIndex) unsupportedSizes(tx *btree.ReadTx, collName string, st *VectorIndexStats) error {
	prefix := vectorIndexNsPrefix(collName, vi.info.Name)
