# Vector search

quarrydb has a built-in vector (embedding) index for approximate nearest-neighbour
(ANN) search, implemented as a btree-resident HNSW graph. It integrates with the
normal `Find()` query pipeline: a `$knn` clause selects the k nearest documents,
ordinary filters and sorting apply on top, and each result carries its distance
to the query.

- **Storage-resident** — the graph lives in the btree, so it's crash-safe,
  MVCC-consistent across readers, and multiprocess-safe for writes. No separate
  in-memory index to build or invalidate.
- **Queried through `Find()`** — there is no separate search call; you express the
  query as `Find({ <vectorField>: {"$knn": {"$query": [...], "$k": 10}} })` and
  combine it with any other filter, sort, limit, and offset. Every verb —
  `Iter`, `Count`, `Update`, `Delete`, `Explain`, and an `Aggregate` `$match`
  prefix — denotes the same k-bounded document set for the same query.

## 1. Create a vector index

Register an index of kind `IndexKindVector` with `VectorParams`:

```go
err := coll.EnsureIndex(ctx, quarrydb.IndexInfo{
    Name: "emb",                       // index name (auto-generated if empty)
    Kind: quarrydb.IndexKindVector,
    Vector: &quarrydb.VectorParams{
        Field:  "embedding",           // path to the embedding field (required)
        Dim:    768,                   // embedding dimension (required)
        Metric: quarrydb.VectorCosine, // VectorCosine (default) | VectorL2 | VectorDot
    },
})
```

`CreateIndex` errors if the index already exists; `EnsureIndex` is idempotent.
Creating the index on a non-empty collection builds it from existing documents
using a **parallel in-RAM build** across all cores, then writes the finished graph
in one pass — far faster than inserting into a live index one vector at a time.

> **Bulk-load pattern.** To load a large dataset, insert all documents *first*
> (a plain doc-store write), *then* create the vector index. The one-shot parallel
> build is ~20× faster per vector than building the graph incrementally. Inserting
> into an already-existing index still works and is fully supported — it's just the
> slower path for a large initial load.

Build (and compaction) parallelism is a process-wide worker budget, default
`GOMAXPROCS`. Cap it with `quarrydb.SetVectorBuildConcurrency(n)` (e.g. `1`–`2`) so
many indexes building at once can't oversubscribe the CPU; it never affects search
or insert/update/delete. Like `InitPageBuffer`, it's a process-global call made once
at startup — not a per-database `Config` field.

Only `Field` and `Dim` are required. Other `VectorParams`:

| Field | Default | Purpose |
|---|---|---|
| `Metric` | `VectorCosine` | distance measure: `VectorCosine`, `VectorL2`, `VectorDot`. `VectorDot` is not supported by the IVF mode (index creation and open fail with `ErrVectorMetricUnsupported`) |
| `M`, `EfConstruction`, `EfSearch` | sensible defaults (0) | HNSW graph/search tuning |
| `Quantization` | `VectorQuantNone` | `VectorQuantInt8` ≈ 4× smaller, RAM-resident vectors |
| `Mode` | `VectorModeBTree` | `VectorModeHybrid` (RAM layer-0 cache), `VectorModeBruteForce` (exact O(N) scan, no graph), `VectorModeIVFSQ` (inverted-file cells of int8 vectors; Cosine/L2 only, always int8) |
| `HybridCacheVectors` | `false` | hybrid only: also cache vectors in RAM for faster search |
| `CompactRatio` | `0` (off) | HNSW: auto-compact the graph when tombstones reach this ratio of live nodes; `IVFSQ`: auto-rebuild (re-train the centroids) when the drift score reaches it |
| `NList`, `NProbe`, `Closure` | `~4·√N`, `16`, `1` | `IVFSQ` only: coarse cells; cells scanned per query (the recall dial); cells each vector is placed in |

An index built by an earlier release in the removed `ivfpq` mode still opens with
its collection but is quarantined: `$knn` on its field and `CompactVectorIndex`
return `ErrVectorIndexUnsupported`, writes leave it untouched, and
`VectorIndexStats.Unsupported` reports it (with the sizes a drop reclaims).
`EnsureIndex` of the same name in another mode fails with `ErrIndexMismatch`
wrapping `ErrVectorIndexUnsupported`: `DropIndex` first, then create it again —
or build the replacement under another name first; unqualified `$knn` prefers
the supported index. Drop the quarantined index before an earlier release opens
the file again: that release would serve it, and this one's writes no longer
maintain it.

## 2. Document shape

The embedding lives in an ordinary field. Two encodings are accepted:

- **Packed vector** (recommended) — store it as the `anyenc` `TypeVectorF32`
  value, built with `Arena.NewVectorF32([]float32{...})`. It's a single packed
  little-endian `[]float32` blob: ~2× smaller in the document store than a number
  array, and decoded zero-copy (no per-element parsing) on both the write and the
  search path.
- **Number array** — a plain JSON/anyenc array of `Dim` numbers, e.g.
  `[0.12, -0.03, ...]`. Convenient when documents arrive as JSON, but larger on
  disk and slower to decode.

Either way the field must hold exactly `Dim` values. Nested paths work
(`Field: "meta.vec"`). Documents missing the field, or whose value isn't a
`Dim`-sized vector/numeric array, are simply not indexed.

```go
// Packed vector type (preferred): build the document with an Arena.
arena := &anyenc.Arena{}
obj := arena.NewObject()
obj.Set("id", arena.NewNumberFloat64(1))
obj.Set("title", arena.NewString("cat"))
obj.Set("lang", arena.NewString("en"))
obj.Set("embedding", arena.NewVectorF32([]float32{0.12, -0.03, /* ... Dim values */}))
coll.Insert(ctx, obj)

// Or a plain JSON array, when that's what you already have:
coll.Insert(ctx, anyenc.MustParseJson(
    `{"id":2, "title":"dog", "lang":"en", "embedding":[0.12, -0.03, ...]}`))
```

The two encodings are interchangeable within a collection — the index reads both,
and you can mix them or migrate by re-inserting documents. Reuse one `Arena`
across documents and call `arena.Reset()` between batches to avoid allocations.

Inserts are batched: pass many documents to one `Insert(...)` call so they share a
single transaction.

## 3. Query: the `$knn` operator

A query becomes a vector search when a **vector-indexed field** carries a `$knn`
clause:

```go
