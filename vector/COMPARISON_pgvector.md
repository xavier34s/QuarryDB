# Comparison: this spike vs pgvector's HNSW

Branch `btree-vector-search`. Companion to [README.md](./README.md) and
[DELETE_UPDATE.md](./DELETE_UPDATE.md).

pgvector is the most relevant point of comparison because the relationship
**pgvector → Postgres** is the same as **this index → quarrydb**: a vector
index riding on a general-purpose, page-based, WAL'd storage engine. So the
comparison is less "who's faster" and more "two opposite answers to the same
question: *where does the graph live at query time?*"

pgvector facts below are sourced from `src/hnsw.h`, `hnswbuild.c`,
`hnswvacuum.c`, the README, and the engineering write-ups linked at the bottom.

---

## The one fundamental difference

| | **This spike** | **pgvector** |
|--|----------------|--------------|
| Where the graph lives at query time | **Fully in RAM** — one contiguous arena; a hop is an array index + pointer-free distance | **On disk**, demand-paged through Postgres' shared-buffer cache; **every hop is a buffer-manager page access** |
| The btree / Postgres role | Durability only — graph is *persisted* to btree namespaces and *reloaded into RAM* on open | The index *is* the on-disk pages — Postgres buffer manager, WAL, MVCC, VACUUM all apply directly |

Everything else flows from that. pgvector scales past RAM and is crash-safe per
transaction, but pays page-fault + lock overhead per hop and MVCC costs on
write. This spike has pointer-speed traversal and no VACUUM machinery, but is
RAM-bound and rebuilds its working set on open.

Crucially: **quarrydb already has the primitives pgvector relies on** — a page
cache (`pcache`), MVCC read snapshots, and a WAL. So pgvector's disk-resident
design is *available* to quarrydb; this spike simply chose the in-memory point
first. That choice is the main thing to revisit (see "The real fork" below).

---

## Side by side

| Dimension | This spike (`FlatHNSW`/`BtreeHNSW`) | pgvector HNSW |
|-----------|-------------------------------------|---------------|
| Graph residency | In-memory arena (SoA) | Disk pages, demand-paged via buffer cache |
| Vector storage | Contiguous `[]float32` slab, dense `uint32` id | Inline in each `HnswElementTuple` |
| Adjacency storage | Flat `[]uint32` arena, block per node | Separate `HnswNeighborTuple` (`(level+2)*m` slots, all layers concatenated), kept on the **same page** as the element when possible |
