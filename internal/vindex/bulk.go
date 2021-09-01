package vindex

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// BulkBuild creates a fresh index over (ids, vecs) by constructing the HNSW graph
// in RAM and serializing every record to the namespaces in ONE bulk pass, in label
// (insertion) order. This is the "build in memory, flush once" pattern every other
// engine uses (pgvector/Lance/DiskANN/usearch); it avoids the per-edge copy-on-write
// B-tree churn of Insert-per-document, the dominant cost of an Insert-built graph.
//
// The in-RAM build mirrors Insert's algorithm exactly — same level RNG draw order,
// same beam search, same neighbour-selection heuristic, same back-link pruning — so
// for a given (seed, order, vectors) it produces a graph byte-identical to the
// per-insert path. The serialized records use the same encoders (encodeVec /
// encodeAdj / meta), so search, incremental Insert, Delete and Compact all work
// against a bulk-built index unchanged.
//
// ids must be unique and len(ids)==len(vecs); each vec must have length p.Dim.
// It runs entirely inside wtx (atomic: on error the tx rolls back).
func BulkBuild(wtx *btree.WriteTx, prefix string, p Params, seed int64, ids [][]byte, vecs [][]float32) (*Index, error) {
	if p.Dim <= 0 {
		return nil, fmt.Errorf("vindex: dim must be > 0")
	}
	if len(ids) != len(vecs) {
		return nil, fmt.Errorf("vindex: ids/vecs length mismatch: %d != %d", len(ids), len(vecs))
	}
	p.withDefaults()
	names := nsNames(prefix)
	var ns [5]*btree.Namespace
	for i, name := range names {
		n, err := ensureNS(wtx, name)
		if err != nil {
			return nil, err
		}
		ns[i] = n
	}
	ix := newIndex(ns, p.Dim, p.M, 2*p.M, p.EfConstruction, p.EfSearch, p.Ml, p.Metric, p.Quantization, seed)

	n := len(vecs)
	for i, v := range vecs {
		if len(v) != ix.dim {
			return nil, fmt.Errorf("vindex: vec %d dim mismatch: got %d want %d", i, len(v), ix.dim)
		}
	}

	b := newRamBuilder(ix, n)
	// Build the graph node by node (label == index), exactly like Insert.
	//
	// Quantization fidelity: the per-insert path traverses against the *stored*
	// vectors, which for int8 are quantized-then-dequantized (lossy) — while the
	// node being inserted is compared as a full-precision query. We replicate that
	// asymmetry: b.full[i] (full, normalized) is used only as the query when
	// inserting i; b.vec[i] (= dequantized for int8, = full otherwise) is what every
	// candidate/neighbour distance uses. Without this, an int8 graph would differ.
	for i := 0; i < n; i++ {
		full := vecs[i]
		if ix.normalize {
			nv := make([]float32, ix.dim)
			full = normalizeInto(nv, vecs[i])
		} else {
			full = append([]float32(nil), vecs[i]...) // own copy (caller may reuse)
		}
		b.full[i] = full
		if ix.quant == QuantNone {
			b.vec[i] = full
		} else {
			enc := encodeVec(nil, full, ix.quant)
