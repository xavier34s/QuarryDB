# quarrydb vector engine — design, approaches & benchmarks

## TL;DR (short description)

quarrydb is an **embedded, btree-resident document store** (MVCC, WAL, crash-safe,
multi-process-safe) with **built-in approximate-nearest-neighbour (ANN) vector
search**. Embeddings live in ordinary documents and are queried through the normal
`Find()` pipeline — a `$knn` clause selects the k nearest documents, ordinary
filters/sorts apply on top, and each result carries its `_distance`. There is no separate vector server
or in-memory index to manage: the index **lives in the same btree as the data**, so
it inherits the store's durability, snapshot isolation, and cross-process semantics.

Two index families, same btree substrate:

- **HNSW** (graph) — `VectorModeBTree` / `VectorModeHybrid` (+ optional RAM vector
  tier) / `VectorModeBruteForce`. Best **search latency/throughput**.
- **IVF-SQ** (inverted file) — `VectorModeIVFSQ`: partition into coarse cells,
  probe a few, scan the int8 vectors stored under them directly. **Best write
  throughput** (~8× HNSW insert at 38k, ~15× at 1M), smallest index, RAM on par
  with HNSW int8 (only the coarse centroids are hot).

Best **search** = HNSW (esp. `hybrid + HybridCacheVectors`); best **writes** = IVF-SQ.
HNSW supports `int8` (~4–4.5× smaller) at ~0.5 pt recall cost; IVF-SQ is int8 by
construction. (A product-quantization flavour, IVF-PQ, was removed: at equal recall
IVF-SQ built, wrote and searched faster, was smaller and used less RAM — its rows are
kept in the tables below for the record.)

---

## How it lands on the btree

Everything is keyed bytes in namespaces inside one MVCC btree. No separate files, no
shadow in-memory structure that can diverge from disk.

### Shared substrate
- **Namespaces** per index, keyed by a big-endian `uint32` *label* (a dense internal
  id). Document id ↔ label is itself a btree map, so deletes/replaces allocate fresh
  labels and the id space stays dense.
- **MVCC copy-on-write + WAL.** Index writes ride the same write transaction as the
  document write — an insert and its indexing commit atomically. Readers see a
  consistent snapshot; a crash leaves either the whole change or none.
- **Multi-process.** Because the index is just btree pages, a second process opening
  the file sees the committed index. After a peer commits index DDL or a compaction
  (which moves the root), the reader **reconciles from the on-disk infos** rather than
  trusting a cached root — verified by cross-process consistency tests (build in a
  subprocess, query/compact in another).

### HNSW layout
- The graph is serialized into the btree: per-node **adjacency** (`:adj`), stored
  **vectors** (`:vec`, f32 or int8), id/label maps (`:lbl`), and meta (`:meta`).
- **`VectorModeHybrid`** adds a RAM **layer-0 mirror** of the graph *adjacency* — a
  pointer-free **CSR base + incremental overlay + dirty ring** (no Go maps, no GC
  scan). A write patches O(changed) labels; large bursts / cross-process gaps fall
  back to a full rebuild; a thrash valve bypasses the mirror under sustained churn.
  RAM ≈ a few MiB, independent of embedding dimension.
- **`HybridCacheVectors`** adds a RAM **vector tier**: layer-0 vector reads come from a
  RAM slab instead of the btree, making each hop pure-RAM. This is the search win
  (sub-0.3 ms p50), at the cost of ≈ the stored vector size in RAM.

### IVF-SQ layout
- A **coarse quantizer** (k-means centroids, `NList` cells) partitions the space;
  each vector is assigned to its cell(s).
- **Inverted lists** are contiguous btree key ranges (cell-major), so a probe is a
  handful of **sequential range scans** — the btree-friendly access pattern.
- **Closure (SPANN-style multi-assignment):** each vector is placed in its `Closure`
  nearest cells so boundary vectors are found at lower `NProbe`.
- The centroid table is held as a **flat arena** (one slice + offset accessors) —
  fewer slice headers, better locality on the assign (insert) path.
- Each cell stores the **int8 full vectors** (per-vector scale, offset-binary
  components; L2 keeps a per-vector squared norm), scanned directly with exact int8
  distance via the float×byte kernel. No codebook beyond the centroids, no encode
  step, no re-rank store — so build/insert are fast and the index is the smallest of
  any mode.
- Search = probe `NProbe` cells → score every member → keep the `ef` best → resolve
  docIDs; results stream back distance-ordered (the planner then skips the sort).

---

## Approaches & techniques (the full list)

| Technique | What it is | Lever |
|---|---|---|
| **HNSW btree-resident graph** | the whole ANN graph in the btree | crash-safe, multi-proc, no rebuild on open |
| **Hybrid layer-0 mirror (CSR)** | pointer-free RAM adjacency mirror | search ≈ btree→1.4–1.8× faster, few MiB, GC-free |
| **Vector tier (`HybridCacheVectors`)** | RAM slab of layer-0 vectors | the search win: sub-0.3 ms p50, several× QPS |
| **int8 scalar quantization** | per-vector scale + int8 components | ~4–4.5× smaller (disk & tier), ~0.5 pt recall |
| **Packed `TypeVectorF32`** | embedding stored as one f32 blob | ~2× smaller docs, zero-copy decode, 1.5–2.7× pipeline |
| **Parallel in-RAM build** | build the graph across all cores, flush once | ~17k vec/s vs ~770 per-insert (~22×) |
| **Parallel compaction** | rebuild live set with the parallel builder | 10k live in 1.4 s; reclaims tombstones |
| **Per-batch insert cache** | RAM arena of hot vectors during a write batch | 2.4× (default 16384) → 3.8× (sized to set) batch insert |
| **`CompactRatio` auto-compaction** | rebuild when tombstones reach ratio×live | caps tombstone growth; ~0.5 default |
| **IVF-SQ (`VectorModeIVFSQ`)** | coarse cells + int8 vectors scanned directly | **~6–9× insert/update vs HNSW**, smallest index, RAM ≈ HNSW int8 |
| **IVF closure** | each vector in its `Closure` nearest cells | recall at lower `NProbe`, at ~Closure× the cell bytes; a higher `NProbe` is usually cheaper |
| **Process-global knobs** | `SetVectorBuildConcurrency`, `InitPageBuffer`+`UseGlobalPageBuffer` | bound build CPU / pre-allocated page slab |
