# Experimental: vector (ANN) search for quarrydb

Status: **experimental spike** on branch `btree-vector-search`. Not wired into
the public `quarrydb` API yet — this package is a self-contained exploration of
how to land approximate-nearest-neighbour (ANN) search on top of the embedded
btree engine, using [`github.com/coder/hnsw`](https://github.com/coder/hnsw) as
the algorithmic reference.

> **Note:** the SIMD distance kernels moved off `viterin/vek` (amd64-only) to the
> vendored **`internal/simd`** package — AVX2/AVX512 on amd64, **NEON/SVE on arm64**,
> int8 byte kernel, pure-Go fallback. So `vector.SIMD()` is now true on Apple
> Silicon too. References to "vek" below are historical (the answer to Q1 is now
> "yes, on every arch, no CGO"). The production index is `internal/vindex`.

The goal was to answer three questions:

1. Can we keep SIMD (vector CPU instructions) for the distance kernels, like the
   reference, without breaking quarrydb's "pure Go, no CGO" rule?
2. How much do quarrydb's memory practices (arenas / struct-of-arrays / pooled
   scratch) buy us over an idiomatic map-and-pointers HNSW?
3. What does it cost to make the index **durable** by persisting it into the
   btree, versus keeping it purely in memory?

## What's here

| File | Approach |
|------|----------|
| `distance.go` | `L2` / `Cosine` / `Dot` distance. SIMD via **`internal/simd`** (vendored weaviate asm: AVX2/AVX512 on amd64, **NEON/SVE on arm64**, pure-Go fallback; **no CGO**) plus scalar & hand-unrolled fallbacks kept only for the benchmark. |
| `brute.go` | Exact flat scan. Ground truth for recall, O(n·dim) per query. |
| `hnsw.go` | **Map-based in-memory HNSW** — a faithful adaptation of coder/hnsw (`map[id]*node` adjacency, per-node pointers). The "idiomatic Go" baseline. |
| `hnsw_flat.go` | **Arena / SoA HNSW** — every vector in one contiguous `[]float32` slab, every adjacency list in one flat `[]uint32` arena, dense `uint32` ids, pooled per-query heaps + epoch-stamped visited set. Allocation-free steady-state search. |
| `heap.go` | Two-heap search frontier + epoch-stamped `visitedList` (arena trick: bump a generation counter instead of clearing N bytes per query). |
| `hnsw_btree.go` | **btree-backed persistent HNSW** — wraps the flat index, persists each node (vector + per-layer adjacency) into btree namespaces, and rebuilds the arenas on reopen straight from the persisted records (no re-construction). |
| `hnsw_flat_delete.go` | **deletes/updates** — tombstone delete, update (delete+reinsert), Compact, Rebuild, and a hard-delete-with-repair variant for cost comparison. See [DELETE_UPDATE.md](./DELETE_UPDATE.md). |
| `idmap.go` + `docindex.go` | **doc-id mapping** — `IDDict` turns quarrydb's `[]byte` document ids into dense `uint32` labels via a flat arena; `DocFlatHNSW` shows the composed `[]byte`-keyed index. |

### Design notes & comparisons

- [DELETE_UPDATE.md](./DELETE_UPDATE.md) — deletes/updates research + measurements (tombstones, compaction, write amplification, RAM, doc-id mapping).
- [COMPARISON_pgvector.md](./COMPARISON_pgvector.md) — vs pgvector (disk-resident buffer-cache-paged graph vs in-memory arena; the "real fork" for quarrydb).
- [COMPARISON_mongodb.md](./COMPARISON_mongodb.md) — vs MongoDB Atlas Vector Search (closest external/API analog; Lucene segment model; quantization; read-your-writes advantage).
- [OPTION_B.md](./OPTION_B.md) — prototype + measurements of paging vectors through the btree page cache (disk-resident graph): pure paging is ~6–10× slower, but a quantized-routing + paged-rerank **hybrid** lands at ~1.7× with a fraction of the RAM (`paged.go`). Includes a realistic **75k markdown-doc / dim-768** capstone where paging holds **94% less RAM**.

`mddata_test.go` (`TestMDDataset`) is the realistic-scale dataset: 75k synthetic topic-clustered markdown documents embedded with the feature-hashing trick (dim 768, cosine) — representative geometry, not uniform-random. Run with `go test ./vector -run TestMDDataset -v` (skipped in `-short`).

- [CROSS_HARDWARE.md](./CROSS_HARDWARE.md) — `cmd/vectorbench` run on three linux/amd64 machines (disk-backed, twice each). Headline: a no-AVX2 box makes distance ~25× slower (vek's fallback is even slower than the unrolled loop) — SIMD presence dominates everything; the hybrid stays the sweet spot (1.3–2.4×) and cold reload-from-disk is 8–37 ms loading only topology.
- [ARM.md](./ARM.md) — how it runs on modern ARM (Apple Silicon / Graviton / mobile). **Now updated:** the NEON kernel landed (`internal/simd`), so `vector.SIMD()` is **true** on arm64 and the old scalar penalty is recovered, int8 included.
- [PLAN_INTEGRATION.md](./PLAN_INTEGRATION.md) — **plan to land this in quarrydb** as a btree-resident vector index (full-btree/Option B): where it plugs into the existing index/write-tx machinery, on-disk namespaces, write/read paths, the cross-process MVCC reliability argument, API, and phasing.

