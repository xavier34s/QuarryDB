package vindex

import (
	"encoding/binary"
	"errors"
	"slices"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// The hybrid-mode layer-0 mirror is a RAM snapshot of HNSW layer 0 — each node's
// layer-0 neighbour list plus the tombstone set — that read searches consult so a
// layer-0 hop avoids btree reads (the bulk of search I/O). The btree stays the
// source of truth; the mirror is derived and snapshot-aligned, never ahead of the
// reader's snapshot (which would dereference labels whose vector isn't visible
// yet) and never silently behind.
//
// It is split into an immutable CSR BASE plus a small per-generation OVERLAY:
//
//   - l0Base is a pointer-free CSR (offsets/edges/deleted-bitset) direct-indexed
//     by the dense [0,nextLabel) label space. No Go maps, no per-node slices: the
//     common (unpatched) lookup is one array index / one bit test, and GC never
//     scans it. The base is immutable and shared across readers; it is rebuilt
//     only on a fold or when no base covers the reader's snapshot.
//
//   - l0Overlay holds just the labels whose layer-0 adjacency or deleted-state
//     changed since the base's generation (a write touches the new node plus its
//     ~m0 back-links, or flips one tombstone bit — a tiny set). Adjacency lives in
//     a u32slab (the vecCache arena pattern: label -> []uint32 run, open-addressed,
//     pointer-free); deletes in a u32set. Built by replaying the in-memory dirty
//     ring and re-reading only the changed labels' :adj at the reader's snapshot,
//     so a search after a write costs O(changed), not O(N).
//
// meta.l0Gen is the generation: every layer-0 write (insert/replace/delete) bumps
// it, and a mirror is valid only for a snapshot whose l0Gen it matches exactly.

// ---------------------------------------------------------------------------
// CSR base
// ---------------------------------------------------------------------------

// l0Base is an immutable CSR snapshot of layer 0 at gen, covering labels [0,n).
// All three slices are pointer-free, so the GC never scans them.
type l0Base struct {
	gen     uint64
	n       uint32   // labels [0,n)
	offsets []uint32 // len n+1; label L's edges are edges[offsets[L]:offsets[L+1]]
	edges   []uint32 // flat layer-0 neighbour lists, concatenated in label order
	deleted []uint64 // tombstone bitset, n/64+1 words
}

func (b *l0Base) neighbors(label uint32) []uint32 {
	if label >= b.n {
		return nil
	}
	return b.edges[b.offsets[label]:b.offsets[label+1]]
}

func (b *l0Base) isDeleted(label uint32) bool {
	if label >= b.n {
		return false
	}
	return b.deleted[label>>6]&(1<<(label&63)) != 0
}

// buildL0Base scans the adjacency namespace at rtx's snapshot and materialises the
// layer-0 CSR + tombstone set, tagged with gen. Records are keyed by big-endian
// label so the cursor yields labels in ascending order; the label space is dense
// over [0,nextLabel) (every inserted label keeps its :adj record, tombstoned or
// not), but any gap is filled as an empty neighbour run for safety.
func buildL0Base(rtx *btree.ReadTx, ix *Index, gen uint64) (*l0Base, error) {
	mt, err := ix.readMeta(rtx)
	if err != nil {
		return nil, err
	}
	n := mt.nextLabel
	b := &l0Base{
		gen:     gen,
		n:       n,
		offsets: make([]uint32, n+1),
		edges:   make([]uint32, 0, int(n)*ix.m0), // m0 is the layer-0 degree cap
		deleted: make([]uint64, n/64+1),
	}
	cur := rtx.NewCursor(ix.vadj)
	defer cur.Close()
	if err = cur.First(); err != nil {
		return nil, err
	}
	var nbrs []uint32
	var expected uint32 // next label we expect, to fill any gaps as empty
	for cur.Valid() {
		kb, kerr := cur.Key()
		if kerr != nil {
			return nil, kerr
		}
		label := binary.BigEndian.Uint32(kb)
		if label >= n {
			break // beyond the snapshot's high-water mark
		}
		// Fill gaps (missing labels) with empty runs at the current edge offset.
		for ; expected < label; expected++ {
