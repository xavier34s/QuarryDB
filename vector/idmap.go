package vector

// idmap.go answers the "how do we link graph nodes to real quarrydb documents"
// question.
//
// quarrydb keys every document by the marshaled bytes of its `id` field
// (`idVal.MarshalTo`) — an arbitrary, variable-length []byte (a string, int,
// objectid, …). There is no numeric rowid. An HNSW arena, on the other hand,
// wants a dense, fixed-width uint32 to index its vector/adjacency slabs.
//
// IDDict bridges the two with **dictionary encoding**: each distinct document id
// is assigned a dense uint32 *label* (a monotonic counter). The label is what
// the graph stores; the document id is recovered from the label only when
// results are returned.
//
// Two ways to keep the label -> id-bytes reverse mapping:
//
//	[][]byte            one slice header (24 B on 64-bit) + one backing array
//	                    PER id  ->  24 B/id of pure overhead, N heap objects for
//	                    the GC to scan, ids scattered across the heap.
//
//	flat arena (this)   all id bytes concatenated in one []byte, plus one
//	                    []uint32 of end-offsets  ->  4 B/id of overhead, exactly
//	                    two heap objects total, ids contiguous.
//
// The arena form is the one quarrydb should use; the benchmark
// (BenchmarkIDMapMem) quantifies the gap.
type IDDict struct {
	forward map[string]uint32 // id bytes -> label
	data    []byte            // all id bytes concatenated
	ends    []uint32          // label -> end offset in data (start = ends[label-1], or 0)
	live    []bool            // label -> not deleted
	liveN   int
}
