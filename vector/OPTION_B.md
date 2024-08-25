# Option B research: paging vectors through the btree (disk-resident HNSW)

Branch `btree-vector-search`. Follows from
[COMPARISON_pgvector.md](./COMPARISON_pgvector.md), which framed the central fork:

- **Option A** (the [README](./README.md) spike): the whole graph + vectors live
  in a contiguous RAM arena; persisted to the btree only for durability.
- **Option B**: keep the graph on disk and **traverse it by paging records
  through the btree's page cache** (`pcache`) — pgvector's residency model — so
  RAM scales with the *graph*, not the *vectors*.

This note prototypes and **measures** Option B instead of theorising. Prototype:
`paged.go` (`PagedHNSW`); measurements: `paged_test.go`.

```
go test ./vector -run TestPagedMatchesMemory -v      # correctness parity with Option A
go test ./vector -run TestPagedVsMemory -v           # latency / RAM / gets-per-query (warm)
go test ./vector -run TestPagedCachePressure -v      # cache < data (the regime B is for)
```

## What was built

`PagedHNSW` keeps only the **graph topology** in RAM (adjacency arena, levels,
entry point, tombstones — ~`M0*4` ≈ 128 B/node) and stores each node's vector in
a `<name>:vec` btree namespace. During search every visited node's vector is read
from the btree (`ReadTx.AppendValue`) into a reusable, zero-copy `[]float32`
scratch (so the measurement reflects the *paging* cost, not a codec). A read
transaction is opened per query (the realistic unit) and the number of btree
lookups is counted. It reuses Option A's exact HNSW traversal, so results are
**byte-identical** to the in-memory index (verified by `TestPagedMatchesMemory`).

## The cost model (why it matters)

A node lookup is a btree **descent** — root → interior → leaf — through the LRU
page cache (4 KiB pages, default 5000-page cache). Two facts make vectors
hostile to this:

- **HNSW is random-access and visits a lot of nodes.** At `efSearch=64` on 20 000
  nodes, a query touches **~1900 nodes** — and Option B turns each into a btree
  point lookup.
- **Vectors are large relative to a page.** A 512 B record (dim 128) packs ~7 per
  4 KiB leaf page; at dim 1536 a record (~6 KiB) exceeds a page and spills to an
  **overflow chain**, so one lookup becomes several page reads. (This is why
  co-locating vector+adjacency in one record is right for *paged reads* even
  though splitting them is right for *writes* — a real tension.)

## Measured — warm cache (in-memory db, no I/O), 20 000 × 128d

| variant | latency | RAM | btree gets/query |
|---------|--------:|-----|-----------------:|
| **A** in-memory arena | **45 541 ns** | 13.9 MiB (full) | 0 |
| **B** paged vectors | 483 501 ns | **3.9 MiB** (topology only) | 1897 |
| **B′** hybrid: route in RAM + page rerank | 67 838 ns | routing-slab + topology | **64** |

- **Pure paging (B) is ~10.6× slower even with zero I/O** — purely the btree
  descent + per-hop overhead over ~1900 lookups. It holds **72% less RAM** (and
