package vector

import (
	"encoding/binary"
	"errors"
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// paged_persist.go gives PagedHNSW a durable, reopenable on-disk form using the
// vector/adjacency SPLIT recommended in DELETE_UPDATE.md §4:
//
//	<name>:topo   one small record per node: key + level + per-layer neighbours
//	<name>:vec    one record per node: the raw vector (paged during search)
//	<name>:pmeta  index parameters + entry point
//
// OpenPaged loads ONLY the :topo records into RAM (the navigable graph) and
// leaves the vectors in :vec, so a reopened index keeps Option B's small
// resident footprint — the topology survives a restart, the vectors stay on
// disk. This is what lets vectorbench build once and then reopen-and-search a
// cold on-disk index without rebuilding.

// newPagedHNSW builds the PagedHNSW wrapper (shared by BuildPagedFromFlat and
// OpenPaged): graph topology in g, vectors read from vecNS.
func newPagedHNSW(g *FlatHNSW, db *btree.DB, vecNS *btree.Namespace, metric Metric) *PagedHNSW {
	sf := make([]float32, g.dim)
	return &PagedHNSW{
		g:        g,
		db:       db,
		vecNS:    vecNS,
		dim:      g.dim,
		dist:     metric.DistanceFor(),
		scratchF: sf,
		scratchB: unsafe.Slice((*byte)(unsafe.Pointer(&sf[0])), g.dim*4),
	}
}

// AttachPaged wraps an in-RAM FlatHNSW with an existing on-disk :vec namespace
// (already populated, e.g. by PersistPaged) without writing anything. The
// returned index can do pure paged Search AND the route-in-RAM SearchHybrid,
// because its topology source g still holds the full vectors in RAM.
func AttachPaged(g *FlatHNSW, db *btree.DB, name string, metric Metric) (*PagedHNSW, error) {
	vecNS, err := db.GetNamespace(name + ":vec")
	if err != nil {
		return nil, err
	}
	return newPagedHNSW(g, db, vecNS, metric), nil
}

func ensureNS(wtx *btree.WriteTx, name string) (*btree.Namespace, error) {
	ns, err := wtx.GetNamespace(name)
	if err == nil {
		return ns, nil
	}
	if !errors.Is(err, btree.ErrNamespaceNotFound) {
		return nil, err
	}
	return wtx.CreateNamespace(name)
}

// PersistPaged writes g to db under name in the split on-disk form (:topo, :vec,
// :pmeta) in a single write transaction.
func PersistPaged(g *FlatHNSW, db *btree.DB, name string, metric Metric) error {
	wtx, err := db.BeginWrite()
	if err != nil {
		return err
	}
	topoNS, err := ensureNS(wtx, name+":topo")
	if err != nil {
		_ = wtx.Rollback()
		return err
	}
	vecNS, err := ensureNS(wtx, name+":vec")
	if err != nil {
		_ = wtx.Rollback()
		return err
	}
	pmetaNS, err := ensureNS(wtx, name+":pmeta")
	if err != nil {
