package vector

import (
	"encoding/binary"
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// PagedHNSW is a prototype of "Option B" from COMPARISON_pgvector.md: instead of
// holding every vector in a contiguous RAM arena, it keeps only the graph
// *topology* (adjacency + levels + entry point) resident and reads each node's
// vector from the btree on demand during traversal — paging it through the same
// page cache (pcache) the btree already maintains. This is the DiskANN-lite /
// pgvector residency model: RAM scales with the graph, not the vectors.
//
// Memory math (per node): the topology is ~M0*4 = 128 B; a vector is dim*4 B
// (512 B at dim=128, 6 KB at dim=1536). So paging the vectors keeps ~80% (dim
// 128) to ~98% (dim 1536) of the data on disk while the navigable graph stays in
// RAM. The cost is one btree point-lookup per visited node instead of one array
// index — that overhead is exactly what TestPagedVsMemory measures.
//
// This prototype borrows an existing FlatHNSW purely for its in-RAM topology
// (neighbors/level/entry/deleted); the vectors it reads come from the btree, not
// from the FlatHNSW slab. Search is single-threaded (one reusable scratch).
type PagedHNSW struct {
	g     *FlatHNSW // topology source (its vector slab is ignored)
	db    *btree.DB
	vecNS *btree.Namespace
	dim   int
	dist  DistanceFunc

	// zero-copy scratch: scratchB aliases the bytes of scratchF, so a btree read
	// into scratchB[:0] lands directly in scratchF as []float32 (no decode copy).
	scratchF []float32
	scratchB []byte

	gets int // btree point-lookups performed (telemetry)
}

// BuildPagedFromFlat persists g's vectors into a <name>:vec btree namespace and
// returns a PagedHNSW that traverses g's topology while reading vectors from the
// btree. g's own vector slab can be released afterwards (the paged index does
// not use it).
func BuildPagedFromFlat(g *FlatHNSW, db *btree.DB, name string, metric Metric) (*PagedHNSW, error) {
	wtx, err := db.BeginWrite()
	if err != nil {
		return nil, err
	}
	var vecNS *btree.Namespace
	if vecNS, err = wtx.GetNamespace(name + ":vec"); err != nil {
		if vecNS, err = wtx.CreateNamespace(name + ":vec"); err != nil {
			_ = wtx.Rollback()
			return nil, err
		}
	}
	var keyBuf [8]byte
	for id := uint32(0); id < uint32(len(g.keys)); id++ {
		binary.BigEndian.PutUint64(keyBuf[:], uint64(id))
		vb := f32bytes(g.vectorAt(id))
		if err := wtx.Put(vecNS, keyBuf[:], vb); err != nil {
			_ = wtx.Rollback()
			return nil, err
		}
	}
	if err := wtx.Commit(); err != nil {
		return nil, err
	}
	if vecNS, err = db.GetNamespace(name + ":vec"); err != nil {
		return nil, err
	}
	return newPagedHNSW(g, db, vecNS, metric), nil
}

// f32bytes reinterprets a []float32 as its little-endian byte view (x86). For a
// portable on-disk format this would be an explicit encode; the prototype reads
// and writes the host layout to isolate the *paging* cost, not the codec cost.
