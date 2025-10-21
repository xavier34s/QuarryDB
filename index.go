package quarrydb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/internal/vindex"
)

// IndexKind selects the kind of index.
type IndexKind uint8

const (
	// IndexKindRange is the default B-tree range/equality index.
	IndexKindRange IndexKind = iota
	// IndexKindVector is an approximate-nearest-neighbour index over a vector
	// (embedding) field. Queried via Find() with a
	// `{field: {"$knn": {"$query": [...], "$k": N}}}` clause; results carry a
	// synthetic _distance field (see docs/vector-search.md).
	IndexKindVector
	// IndexKindFulltext is an inverted full-text index over one or more text
	// fields, queried with the $text operator and ranked by BM25. See
	// docs/fts/DESIGN.md.
	IndexKindFulltext
)

// VectorMetric selects the distance measure for a vector index.
type VectorMetric uint8

const (
	VectorCosine VectorMetric = iota
	VectorL2
	VectorDot
)

func (m VectorMetric) toVindex() vindex.Metric {
	switch m {
	case VectorL2:
		return vindex.L2
	case VectorDot:
		return vindex.Dot
	default:
		return vindex.Cosine
	}
}

// VectorQuantization selects how the index stores vectors.
type VectorQuantization uint8

const (
	// VectorQuantNone stores full float32 vectors (default).
	VectorQuantNone VectorQuantization = iota
	// VectorQuantInt8 stores scalar-quantized int8 vectors (~4x less storage /
	// page-cache RAM) at a small recall cost.
	VectorQuantInt8
)

func (q VectorQuantization) toVindex() vindex.Quantization {
	if q == VectorQuantInt8 {
		return vindex.QuantInt8
	}
	return vindex.QuantNone
}

// VectorMode selects the index strategy for a vector index.
type VectorMode uint8

const (
	// VectorModeBTree stores the full HNSW graph in the btree (default): lowest
	// RAM, multiprocess-safe writes, approximate search.
	VectorModeBTree VectorMode = iota
	// VectorModeHybrid is VectorModeBTree plus a RAM-resident copy of HNSW layer 0
	// for faster search; the btree remains the source of truth.
	VectorModeHybrid
	// VectorModeBruteForce stores no index data — the index is only a declaration
	// that a field is a vector. Search scans the collection and computes exact
	// distances: ~free writes, ~0 storage, exact (100%) recall, O(N) search.
	VectorModeBruteForce
	// vectorModeIVFPQ is the removed IVF-PQ mode. The value stays reserved so an
	// index an earlier version built in it is recognised: such an index is
	// quarantined at open (see loadVectorIndexAs) and can only be dropped.
	vectorModeIVFPQ
	// VectorModeIVFSQ is a btree-resident IVF index: vectors are partitioned into
	// nlist coarse cells (k-means) and each is stored under its cell(s) as an
	// int8 scalar-quantized full vector. Search probes a few cells — contiguous
	// btree range scans, no random graph traversal — scoring every record by exact
	// int8 distance; no re-rank. Only the coarse centroids are hot in RAM. Fast
	// writes (an insert assigns a cell and writes one record), approximate recall
	// set by NProbe. See VectorParams NList/NProbe/Closure.
	VectorModeIVFSQ
)

func (m VectorMode) String() string {
	switch m {
	case VectorModeHybrid:
		return "hybrid"
	case VectorModeBruteForce:
		return "brute"
	case vectorModeIVFPQ:
		return "ivfpq"
	case VectorModeIVFSQ:
		return "ivfsq"
	default:
		return "btree"
	}
}

// isIVF reports whether this mode is an IVF index (the internal/vivf backend).
func (m VectorMode) isIVF() bool { return m == VectorModeIVFSQ }

// isRemoved reports whether this mode once existed and was removed: the catalog
// may still describe an index in it, which no backend can serve.
func (m VectorMode) isRemoved() bool { return m == vectorModeIVFPQ }

// isBruteForce reports whether this mode keeps no on-disk index structure.
func (m VectorMode) isBruteForce() bool { return m == VectorModeBruteForce }

// VectorParams configures a vector (HNSW) index.
type VectorParams struct {
	// Field is the path to the embedding field (an array of numbers).
	Field string `json:"field"`
	// Dim is the embedding dimension.
	Dim int `json:"dim"`
	// M / EfConstruction / EfSearch tune the HNSW graph; 0 = sensible defaults.
	M              int `json:"m,omitempty"`
	EfConstruction int `json:"efConstruction,omitempty"`
	EfSearch       int `json:"efSearch,omitempty"`
	// Metric is the distance measure (default cosine).
	Metric VectorMetric `json:"metric"`
	// Quantization selects the stored vector format of the HNSW modes (default
	// full float32). VectorModeIVFSQ always stores int8: the value has no effect
	// on its storage but stays part of the definition EnsureIndex compares.
	Quantization VectorQuantization `json:"quantization,omitempty"`
	// Mode selects the index strategy (default btree). See VectorMode.
	Mode VectorMode `json:"mode,omitempty"`
	// HybridCacheVectors, for VectorModeHybrid, also caches vectors in RAM (the
	// "vector tier") so layer-0 search avoids btree vector reads entirely — the
	// bulk of search cost. RAM ≈ liveVectors × recordSize (use int8 to keep it
	// small). Ignored unless Mode == VectorModeHybrid.
	HybridCacheVectors bool `json:"hybridCacheVectors,omitempty"`

	// CompactRatio enables automatic compaction of the HNSW graph. Deletes and
	// replaces only tombstone nodes; when tombstones reach CompactRatio × live
	// nodes, the index is rebuilt to reclaim them (dropping dead nodes, superseded
	// vectors, and re-densifying labels). 0 (the default) disables auto-compaction
	// — the index is then only compacted via Collection.CompactVectorIndex.
	//
	// Choosing a value (measured — see TestVectorCompactThreshold): tombstoned
	// nodes are still traversed during search, so latency rises roughly linearly
	// with the deleted/live ratio (recall does NOT — it holds/improves as the live
	// set shrinks). Search latency degrades ~30% at a ratio of ~0.2–0.25, ~50% at
	// ~0.5, and ~2x at ~1.0 (steeper at larger N / higher dim). With
	// HybridCacheVectors, tombstones also inflate the RAM vector tier (it tracks
	// the label high-water mark, not the live set), so compaction reclaims RAM too.
	// A rebuild costs ~one re-insert of the live set, so the amortized compaction
	// cost per delete is ~insertCost / CompactRatio — i.e. a smaller ratio caps
	// latency tighter but rebuilds far more often. Balanced default: ~0.5. Use
	// ~0.25 only for read-latency-sensitive, delete-light workloads.
	//
	// Auto-compaction runs synchronously, in its own transaction, right after the
	// self-contained write that crosses the threshold — never inside a
	// caller-managed transaction. The rebuild is O(live) at ~850 nodes/s for dim
	// 768 (measured, see TestVectorCompactTiming): ~23 s to rebuild 19k live, ~45 s
	// for 38k. It surfaces as a latency spike on the triggering write, so for large
	// indexes prefer leaving this 0 and scheduling Collection.CompactVectorIndex in
	// a maintenance window.
	// Ignored for VectorModeBruteForce.
	//
	// For VectorModeIVFSQ, CompactRatio instead bounds *centroid drift*: IVF deletes
	// are physical (no tombstones), but the centroids are frozen at build, so as the
	// data distribution shifts the partition degrades. CompactRatio triggers an
	// automatic rebuild (re-train from the live set) when the drift score —
	// max(reconstruction-error ratio − 1, churn ratio) — reaches it. ~0.5 rebuilds
	// once the writes since the build reach half its size, or new data fits the
	// centroids ~50% worse; 0 disables auto-rebuild (use
	// Collection.CompactVectorIndex manually).
	CompactRatio float64 `json:"compactRatio,omitempty"`

	// IVF parameters (Mode == VectorModeIVFSQ only). Zero values pick defaults.
	//
	// NList is the number of coarse cells (k-means centroids); 0 ⇒ ~4·√N at build.
	// More cells = finer partition = fewer vectors scanned per probe, but more
	// centroids to compare and a larger training requirement.
	NList int `json:"nList,omitempty"`
	// NProbe is how many cells a search scans (the recall/speed dial); 0 ⇒ 16.
	// Higher = more recall, more cells scanned.
	NProbe int `json:"nProbe,omitempty"`
	// Closure is the multi-assignment factor: each vector is placed in its Closure
	// nearest cells so boundary vectors are found at lower NProbe (SPANN closure).
	// 0/1 = single assignment. Every extra cell stores a full int8 record, so the
	// index grows ~Closure×; a higher NProbe is usually the cheaper dial.
	Closure int `json:"closure,omitempty"`
}

// IndexInfo provides information about an index.
type IndexInfo struct {
	// Name is the name of the index. If empty, it will be generated
	// based on the fields (e.g., "name,-createdDate").
	Name string `json:"name"`

	// Fields are the fields included in the index. Each field can specify
	// ascending (e.g., "name") or descending (e.g., "-createdDate") order.
	Fields []string `json:"fields"`

	// Unique indicates whether the index enforces a unique constraint.
	Unique bool `json:"unique"`

	// Sparse indicates whether the index is sparse, indexing only documents
	// that carry every indexed field.
	//
	// Presence is existence, as in MongoDB: a field that is explicitly null is
	// present and is indexed under the null key; only a missing field keeps a
	// document out. The index therefore holds exactly the documents matching
	// {$exists: true} on each of its fields.
	//
	// A COMPOUND sparse index diverges from MongoDB, which keeps a document
	// carrying ANY indexed field: here every indexed field must exist.
	//
	// Over a path through an array of objects the rule is per document: each
	// indexed field must exist in SOME element. Every key is then written
	// unless all of its fields are missing in that element —
	// {"a":[{"b":1},{"c":2}]} under (a.b, a.c) has keys (1, null) and
	// (null, 2) — so a document that matches through different elements is
	// still reachable by the seek on the leading field.
	//
	// As a consequence, the planner only uses a sparse index for a query that
	// guarantees every indexed field exists; otherwise it would silently drop
	// matching documents the index never stored. {$exists: true}, a range, an
	// equality to a non-null value, {$type: "null"} and {$ne: null} give that
	// guarantee; an equality to null, an $in holding null, {$exists: false}
	// and any other predicate that matches a missing field do not. A sibling
	// predicate that admits a missing field and bounds the same field takes
	// the index back out — {$exists: true, $eq: null} does not use it —
	// except $ne, whose bounds hold every key the index wrote.
	//
	// An index whose fields are all top-level provides its sort order; one
	// over a DOTTED path never does. A document fanning out through an array
	// of objects can keep a single key while its sort key is a missing leaf
	// (which sorts as null), so such a query always sorts the rows itself.
	//
	// For a unique sparse index, documents missing a field coexist freely,
	// since none of them are indexed; an explicit null is a value and is held
	// unique.
	Sparse bool `json:"sparse"`

	// Kind selects the index type (range by default, full-text, or vector).
	Kind IndexKind `json:"kind,omitempty"`

	// Fulltext configures a full-text index when Kind == IndexKindFulltext.
	Fulltext *FulltextParams `json:"fulltext,omitempty"`

	// Vector configures a vector index when Kind == IndexKindVector.
	Vector *VectorParams `json:"vector,omitempty"`
}

// FulltextParams configures a full-text index. All fields are optional; the
// zero value reproduces the default BM25 scoring. Per-field weights (Weights)
// and analyzer/stemming selection are reserved for a later version. The default
// analyzer (NFKC + case-fold + UAX#29 + CJK bigram) is used for all fields.
type FulltextParams struct {
	// Weights is the per-field BM25F boost, keyed by indexed field name (each key
	// must be one of IndexInfo.Fields). A field absent from the map has weight 1.0.
	// Mirrors MongoDB's text-index weights option, but scoring is BM25F: the
	// per-field term frequencies are combined as Σ weight_f · tf_f and then scored
	// with standard BM25 saturation + length normalization. Set at index creation;
	// changing a weight only changes ranking (no re-index needed — weights are read
	// at query time). Boosting e.g. {"title": 5} ranks title matches above body.
	Weights map[string]float64 `json:"weights,omitempty"`
	// B is the BM25 length-normalization parameter, in [0,1]. 0 ⇒ the default
	// 0.75. Lower values reduce the bias toward short documents (e.g. 0.4 is a
	// reasonable choice for a corpus of mixed-length notes); 0 disables length
	// normalization entirely — but note 0 is read as "use the default", so to
	// approach no normalization use a small value rather than exactly 0.
	B float64 `json:"b,omitempty"`
	// K1 is the BM25 term-frequency saturation parameter (>= 0). 0 ⇒ the default
	// 1.2. Higher values make repeated term occurrences count for more.
	K1 float64 `json:"k1,omitempty"`
}

func (i IndexInfo) createName() string {
	return strings.Join(i.Fields, ",")
}

// Index represents an index on a collection.
type Index interface {
	// Info returns the IndexInfo for this index.
	Info() IndexInfo

	// Len returns the length of the index as the transaction of ctx has it;
	// ErrIndexNotFound if that transaction has no index of this name.
	Len(ctx context.Context) (int, error)
}

func indexNsName(collName, indexName string) string {
	return "ix:" + collName + ":" + indexName
}

// newIndex binds an index of the collection, under the name collName that the
// view it is read from has for it. The captured identity is immutable
// afterwards (see the field comment).
func newIndex(c *collection, collName string, info IndexInfo, ns *btree.Namespace) (idx *index, err error) {
	idx = &index{
		info:       info,
		c:          c,
		ns:         ns,
		nsName:     indexNsName(collName, info.Name),
		catalogKey: indexKey(collName, info.Name),
		mkKey:      multikeyKey(ns.Name()),
	}
	if err = idx.init(); err != nil {
		return nil, err
	}
	return
}

type index struct {
	c    *collection
	info IndexInfo
	ns   *btree.Namespace

	fieldNames []string
	fieldPaths [][]string
	reverse    []bool

	// sketch is the WRITER-OWNED live selectivity sketch. It is mutated in place
