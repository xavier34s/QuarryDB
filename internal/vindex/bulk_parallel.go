package vindex

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// buildSem bounds the total number of concurrent index-build / compaction workers
// across the whole process. Every parallel build draws workers from one shared
// budget, so many simultaneous builds cannot oversubscribe the CPU regardless of
// how many indexes build at once. Default budget is GOMAXPROCS.
type buildSem struct{ ch chan struct{} }

var curBuildSem atomic.Pointer[buildSem]

func init() {
	n := max(runtime.GOMAXPROCS(0), 1)
	curBuildSem.Store(&buildSem{ch: make(chan struct{}, n)})
}

// SetBuildConcurrency sets the process-wide budget of concurrent build/compaction
// workers. n < 1 is treated as 1. In-flight builds keep the budget they captured.
func SetBuildConcurrency(n int) {
	if n < 1 {
		n = 1
	}
	curBuildSem.Store(&buildSem{ch: make(chan struct{}, n)})
}

// BulkBuildParallel is BulkBuild with a concurrent in-RAM graph construction
// phase, then the same single-threaded bulk flush. This is the technique hnswlib
// and Lance use: many workers insert into one shared in-RAM graph guarded by
// per-node locks. It trades the byte-identical determinism of BulkBuild for
// near-linear build speedup (the graph-construction CPU, not the btree writes, is
// the dominant build cost). The resulting graph is a valid HNSW of equivalent
// recall, not byte-identical (it depends on insertion interleaving).
//
// threads <= 0 uses GOMAXPROCS. Levels are drawn sequentially from the index RNG
// (deterministic), so only the connection order is nondeterministic.
func BulkBuildParallel(wtx *btree.WriteTx, prefix string, p Params, seed int64, ids [][]byte, vecs [][]float32, threads int) (*Index, error) {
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

	pb := newPBuilder(ix, n)
	// Prepare vectors (full query + candidate representation) — single-threaded so
	// the level RNG draw order is deterministic and allocations are race-free.
	for i := 0; i < n; i++ {
		full := vecs[i]
		if ix.normalize {
			nv := make([]float32, ix.dim)
			full = normalizeInto(nv, vecs[i])
		} else {
			full = append([]float32(nil), vecs[i]...)
		}
		pb.full[i] = full
		lvl := ix.randomLevel()
		pb.levels[i] = lvl
		pb.links[i] = make([]uint32, pb.slotsFor(lvl))
		pb.cnt[i] = make([]uint16, lvl+1)
	}

	if n > 0 {
		pb.entry = 0
		pb.top = pb.levels[0]
		pb.build(threads)
		pb.repair(threads) // recover the recall the concurrent build cost
	}

	// Bulk flush (single-threaded), label order.
	mt := &meta{
		dim: ix.dim, metric: p.Metric, m: ix.m, m0: ix.m0,
		efC: ix.efC, efS: ix.efS, ml: ix.ml, quant: ix.quant,
		count: int64(n), nextLabel: uint32(n), deletedCount: 0,
		hasEntry: n > 0, entryLabel: pb.entry, topLayer: pb.top,
		l0Gen: uint64(n),
		build: newBuild(),
	}
	var kbuf, vbuf []byte
	var lb [4]byte
	nbrs := make([][]uint32, 0, 8)
	for label := 0; label < n; label++ {
		kbuf = labelKey(kbuf, uint32(label))
		if ix.quant == QuantNone {
			if err := wtx.Put(ix.vvec, kbuf, f32bytes(pb.full[label])); err != nil {
				return nil, err
			}
		} else {
			vbuf = encodeVec(vbuf[:0], pb.full[label], ix.quant)
			if err := wtx.Put(ix.vvec, kbuf, vbuf); err != nil {
				return nil, err
			}
		}
		if err := wtx.Put(ix.vlbl, kbuf, ids[label]); err != nil {
			return nil, err
		}
		lvl := pb.levels[label]
		nbrs = nbrs[:0]
		for lc := int32(0); lc <= lvl; lc++ {
			o := pb.off(lc)
			c := int(pb.cnt[label][lc])
			nbrs = append(nbrs, pb.links[label][o:o+c])
		}
		vbuf = encodeAdj(vbuf[:0], lvl, false, nbrs)
		if err := wtx.Put(ix.vadj, kbuf, vbuf); err != nil {
			return nil, err
		}
		binary.LittleEndian.PutUint32(lb[:], uint32(label))
		if err := wtx.Put(ix.vdoc, ids[label], lb[:]); err != nil {
			return nil, err
		}
	}
	if err := ix.writeMeta(wtx, mt); err != nil {
		return nil, err
	}
	ix.build = mt.build
	return ix, nil
}

// pBuilder is the concurrent in-RAM HNSW. Adjacency is stored in per-node
// fixed-size slices (allocated once, never reassigned), each guarded by a per-node
// RWMutex so neighbour reads (traversal) and writes (connect) are race-free.
type pBuilder struct {
	ix     *Index
	m, m0  int
	full   [][]float32
	levels []int32

	links [][]uint32 // links[i] fixed; layer lc occupies [off(lc), off(lc)+m_lc)
	cnt   [][]uint16 // cnt[i][lc] = neighbour count at layer lc
	locks []sync.RWMutex

	repairEf int

	entryMu sync.Mutex
