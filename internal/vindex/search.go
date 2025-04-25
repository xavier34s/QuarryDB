package vindex

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// Candidate is one ANN result: the document id and its distance to the query.
type Candidate struct {
	DocID    []byte
	Distance float32
}

// SearchCandidates runs the ANN beam search and returns up to ef live
// candidates with their distances, in (distance, docId) ascending order — a
// TOTAL order, so identical queries on identical snapshots return identical
// sequences (query verb coherence). Membership of the ef-cut is likewise
// deterministic: the beam admits at the boundary by (dist, label), so the
// result is the unique (dist,label)-smallest ef of the visited set. Unlike
// Search it does NOT rank/truncate to k — the query pipeline's k-cut/sort/limit
// own the final windowing.
func (ix *Index) SearchCandidates(rtx *btree.ReadTx, query []float32, ef int) ([]Candidate, error) {
	if len(query) != ix.dim {
		return nil, fmt.Errorf("vindex: dim mismatch: got %d want %d", len(query), ix.dim)
	}
	mt, err := ix.readMeta(rtx)
	if err != nil {
		return nil, err
	}
	if !mt.hasEntry {
		return nil, nil
	}
	if ef <= 0 {
		ef = ix.efS
	}
	s := ix.getSearcher(rtx, query)
	defer ix.putSearcher(s)
	if ix.normalize {
		s.normBuf = normalizeInto(s.normBuf, query)
		s.query = s.normBuf
	}
	// Enable the int8 byte-kernel distance for this (read-only) search and
	// precompute Σquery, the offset-binary correction term. Never set on Insert.
	if ix.distInt8 != nil {
		s.byteDistOn = true
		var sum float32
		for _, x := range s.query {
			sum += x
		}
		s.qsum = sum
	}
	s.checkDeleted = mt.deletedCount > 0
	// The RAM mirror and vector tier are fed ONLY from committed snapshots. On a
	// writer's view the meta gen/labels may be uncommitted: publishing a mirror
	// tagged with an uncommitted gen, or growing the tier past an uncommitted
	// nextLabel, would serve rolled-back adjacency/vectors to committed readers
	// once a later commit reuses the same gens/labels. A search inside a write tx
	// instead falls back to direct btree reads (nil l0/tierData), which correctly
	// see the tx's own in-progress graph.
	if ix.hybrid && !rtx.IsWriteTx() {
		if s.l0, err = ix.layer0Mirror(rtx, mt); err != nil {
			return nil, err
		}
		if ix.vecCache {
			if s.tierData, err = ix.vtier.ensure(rtx, ix.vvec, mt.nextLabel); err != nil {
				return nil, err
			}
			s.tierStride = ix.vtier.stride
		}
	}
	epn := mt.entryLabel
	for lc := mt.topLayer; lc > 0; lc-- {
		if epn, err = s.greedyClosest(epn, lc); err != nil {
			return nil, err
		}
	}
	found, err := s.searchLayer(epn, ef, 0)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(found))
	var kbuf []byte
	for _, c := range found {
		docID, derr := rtx.Get(ix.vlbl, labelKey(kbuf, c.label))
		if derr != nil {
			return nil, derr
		}
		out = append(out, Candidate{DocID: append([]byte(nil), docID...), Distance: c.dist})
	}
	// found arrives (dist, label)-ascending from the beam; re-sort ties by docId
	// so the returned sequence is the (distance, docId) total order the query
	// layer's TotallyOrdered contract promises (labels are insertion-ordered,
	// docIds are not — the two tie orders differ).
	slices.SortFunc(out, func(a, b Candidate) int {
		if a.Distance != b.Distance {
			return cmp.Compare(a.Distance, b.Distance)
		}
		return bytes.Compare(a.DocID, b.DocID)
	})
	return out, nil
}

// EfSearch returns the index's default query-time candidate-list size.
func (ix *Index) EfSearch() int { return ix.efS }

// searcher carries the reusable per-operation buffers for traversing the
// btree-resident graph. One searcher serves a single Insert or Search call
// (not safe to share across goroutines). Vectors are read zero-copy into
// float32-backed scratch; adjacency into a reused byte buffer.
type searcher struct {
	ix    *Index
	rtx   *btree.ReadTx
	query []float32

	// l0 is the RAM layer-0 mirror for hybrid-mode READ searches; when set,
	// layer-0 neighbour and deleted lookups are served from it instead of the
	// btree. nil on the write path (Insert), which must see the in-progress graph.
	l0 *l0Mirror

