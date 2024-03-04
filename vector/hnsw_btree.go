package vector

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// BtreeHNSW lands the arena HNSW on top of quarrydb's embedded btree engine.
// It keeps the working graph in memory as a FlatHNSW (so search runs at
// in-memory speed) while durably persisting every node — vector + per-layer
// adjacency — into two btree namespaces:
//
//	<name>:meta   one record with the index parameters + entry point
//	<name>:nodes  one record per node, keyed by the dense id (8-byte big-endian)
//
// Because ids are dense and big-endian-keyed, a forward cursor over the nodes
// namespace yields them in id order, which is exactly the order FlatHNSW needs
// to rebuild its arenas on reload (no re-construction, no re-randomised levels).
//
// Writes are buffered: Add mutates the in-memory graph and records which nodes
// changed; Flush persists the dirty set + meta in a single write transaction.
// This batches the (relatively expensive) durable writes the same way a bulk
// import would.
//
// BtreeHNSW is not safe for concurrent Add/Flush; serialise those externally.
// Concurrent Search is safe (it only reads the in-memory FlatHNSW).
type BtreeHNSW struct {
	db      *btree.DB
	nodesNS *btree.Namespace
	metaNS  *btree.Namespace
	tombNS  *btree.Namespace
	flat    *FlatHNSW
	metric  Metric
	dim     int

	mu      sync.Mutex
	dirty   map[uint32]struct{}
	tombing map[uint32]struct{} // ids tombstoned since last Flush

	stats WriteStats
}

// WriteStats accumulates write-amplification telemetry. RecordsWritten counts
// btree Put calls; the byte counters split node-record payload into the
// (large, rarely-changing) vector part and the (small, churning) adjacency part
// — the split that motivates storing them in separate namespaces.
type WriteStats struct {
	Flushes        int
	RecordsWritten int // total btree Put calls (nodes + tombstones + meta)
	NodeRecords    int // node Puts only
	Tombstones     int // tombstone Puts
	BytesWritten   int // total payload bytes
	VectorBytes    int // of node payloads, the vector portion
	AdjacencyBytes int // of node payloads, the adjacency portion
}

const (
	btreeMetaVersion = 2
	btreeMetaKey     = "meta"
	tombMark         = 1
)

// OpenBtreeHNSW opens (or creates) a persistent index named name inside db. If
// the namespaces already hold an index its parameters and dim are taken from
// the stored meta and the dim/metric arguments are only used when creating a
// fresh index.
func OpenBtreeHNSW(db *btree.DB, name string, dim int, m Metric) (*BtreeHNSW, error) {
	b := &BtreeHNSW{db: db, metric: m, dim: dim,
		dirty: make(map[uint32]struct{}), tombing: make(map[uint32]struct{})}

	// Ensure namespaces exist.
	wtx, err := db.BeginWrite()
	if err != nil {
		return nil, err
	}
	for _, ns := range []string{name + ":meta", name + ":nodes", name + ":tomb"} {
		if _, err := wtx.GetNamespace(ns); err != nil {
			if !errors.Is(err, btree.ErrNamespaceNotFound) {
				_ = wtx.Rollback()
				return nil, err
			}
			if _, err := wtx.CreateNamespace(ns); err != nil {
				_ = wtx.Rollback()
				return nil, err
			}
		}
	}
	if err := wtx.Commit(); err != nil {
		return nil, err
	}

	if b.metaNS, err = db.GetNamespace(name + ":meta"); err != nil {
		return nil, err
	}
	if b.nodesNS, err = db.GetNamespace(name + ":nodes"); err != nil {
		return nil, err
	}
	if b.tombNS, err = db.GetNamespace(name + ":tomb"); err != nil {
		return nil, err
	}

	if err := b.load(); err != nil {
		return nil, err
	}
	b.flat.notifyDirty = func(id uint32) { b.dirty[id] = struct{}{} }
	b.flat.notifyDelete = func(id uint32) { b.tombing[id] = struct{}{} }
	return b, nil
}

// load reconstructs the in-memory FlatHNSW from the persisted records.
func (b *BtreeHNSW) load() error {
	rtx, err := b.db.BeginRead()
	if err != nil {
		return err
	}
	defer rtx.Rollback()

	metaBytes, err := rtx.Get(b.metaNS, []byte(btreeMetaKey))
	if errors.Is(err, btree.ErrKeyNotFound) {
		// fresh index
		b.flat = NewFlatHNSW(b.dim, b.metric, 0)
		return nil
	}
	if err != nil {
		return err
	}
