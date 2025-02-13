package quarrydb

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/klauspost/compress/s2"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
)

// IndexStats describes the storage footprint and sketch state of a single index.
type IndexStats struct {
	// Name is the index name.
	Name string

	// Fields are the indexed fields, with leading '-' marking descending order.
	Fields []string

	// Unique reports whether the index enforces a unique constraint.
	Unique bool

	// Sparse reports whether the index skips documents missing the fields.
	Sparse bool

	// Outdated reports that the entries are of another index format and the
	// planner does not use the index: Open could not rebuild it (a unique
	// index whose documents the current format finds duplicate, a document
	// this release rejects), or an older release created it while this
	// process ran. Writes keep maintaining it, so a unique one can reject
	// writes. Drop and recreate it once the data allows.
	Outdated bool

	// EntryCount is the number of entries (key/value pairs) in the index B-tree.
	EntryCount int

	// PayloadBytes is the sum of key+value byte lengths across all entries.
	PayloadBytes int

	// SizeBytes is the physical on-disk size of the index B-tree, computed as
	// its page count (including overflow pages) times the database page size.
	SizeBytes int

	// SketchDocCount is the document count tracked by the index sketch.
	SketchDocCount uint64

	// SketchSize is the number of buckets in the index sketch.
	SketchSize int

	// SketchDistribution summarizes the sketch's bucket frequency distribution.
	SketchDistribution qplanner.SketchDistribution
}

// VectorIndexStats describes a vector (HNSW) index: its parameters, node
// occupancy, and the physical size of its backing namespaces.
type VectorIndexStats struct {
	// Name is the index name.
	Name string

	// Field is the indexed embedding field path.
	Field string

	// Dim is the embedding dimension; Metric is the distance metric.
	Dim    int
	Metric string
	// Mode is the index strategy ("btree" | "hybrid" | "brute" | "ivfsq"; "ivfpq"
	// only for an Unsupported index).
	Mode string
	// Quantization is the stored vector format ("none" | "int8").
	Quantization string
	// Unsupported reports an index built by an earlier version in a mode this
	// one no longer supports (see ErrVectorIndexUnsupported): it is neither
	// searched nor maintained, only its namespace sizes are reported (no
	// counts), and it should be dropped and recreated in a supported mode.
	Unsupported bool

	// M / EfSearch are the HNSW graph parameters.
	M        int
	EfSearch int

	// NodeCount is the number of nodes ever allocated (including tombstones);
	// LiveCount excludes tombstones; DeletedCount is the tombstone count. A high
	// DeletedCount/NodeCount ratio signals that a compaction/rebuild is due.
	NodeCount    int
	LiveCount    int
	DeletedCount int

	// VectorBytes / GraphBytes / MappingBytes / MetaBytes are the on-disk sizes
	// of the vector, adjacency, docId<->label, and meta namespaces respectively.
	// For IVF-SQ the int8 cell records are the vectors (VectorBytes) and the
	// centroid table is the graph (GraphBytes); for an Unsupported IVF-PQ index
	// its re-rank store is the vectors and its codes + codebooks the graph.
	VectorBytes  int
	GraphBytes   int
	MappingBytes int
	MetaBytes    int

	// SizeBytes is the total physical size of the index (sum of the above).
	SizeBytes int
}

// CollectionStats describes the storage footprint of a collection: its
// documents, compression effectiveness and per-index sizes.
type CollectionStats struct {
	// Name is the collection name.
	Name string

	// DocCount is the number of documents in the collection.
	DocCount int

	// StoredDocsBytes is the sum of stored document value bytes. When
	// compression is enabled this counts the compressed form.
	StoredDocsBytes int

	// UncompressedDocsBytes is the sum of document value bytes after
	// decompression. It equals StoredDocsBytes when nothing is compressed.
	UncompressedDocsBytes int

