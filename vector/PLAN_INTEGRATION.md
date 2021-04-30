# Plan: landing a btree-resident vector index in quarrydb

Branch `btree-vector-search`. This is the integration plan for turning the
experimental `vector` package into a real quarrydb index type, using the
**full-btree (Option B)** design: the HNSW graph lives entirely in btree
namespaces and is traversed/mutated through transactions. No per-process
in-memory graph.

## Why full-btree (the decision)

quarrydb is multi-process: multiple OS processes open the same DB and read/write
through the SQLite-derived btree (WAL + MVCC snapshots + cross-process locks).

- An **in-memory HNSW** (Option A) would be a per-process cache of the graph.
  When another process commits an insert, every other process's in-memory
  layer-0 + adjacency is silently stale — the same class of bug the index
  **sketch staleness** machinery already exists to paper over, but far worse
  (a stale graph returns wrong neighbours, not just wrong cost estimates).
- A **btree-resident graph** has no such layer: the graph *is* committed btree
  data. A reader's MVCC snapshot sees a consistent committed graph; a writer's
  HNSW mutations commit **atomically with the document** in the same write tx.
  Cross-process correctness, crash-safety, and read-your-writes come for free
  from the engine — nothing to invalidate or sync.

Measured cost (OPTION_B.md / CROSS_HARDWARE.md): paged search is ~1.7–6× the
in-memory arena warm, less on slow CPUs; the hybrid (quantized routing) recovers
most of it later. Fast enough, and the reliability win is decisive.

## Where it plugs in (existing machinery)

The current indexes already do exactly what we need — they live in btree
namespaces and mutate inside the collection write tx. We mirror that:

| existing (`index`) | vector index |
|---|---|
| namespace `ix:<coll>:<name>` | namespaces `v*:<coll>:<name>` (below) |
| `Index` interface (`Info`, `Len`) | same interface, `IndexInfo.Kind = Vector` |
| `insertKeys(tx, it)` @ `collection.go:331` | `vectorInsert(tx, it)` — HNSW insert |
| `deleteKeys(tx, it)` @ `collection.go:541` | `vectorDelete(tx, it)` — tombstone |
| update = delete+insert @ `collection.go:460` | same: tombstone old + insert new |
| `CreateIndex` builds from existing docs | same: scan docs, HNSW-insert each |
| `c.loadIndexes()` CoW snapshot | unchanged (vector index is just another entry) |

No new transaction plumbing: the write hooks already run inside `*btree.WriteTx`,
and search runs inside `*btree.ReadTx` via `db.doReadTx`.

## On-disk layout (namespaces)

Keyed by a dense `uint32` **label** (HNSW needs dense ids; documents are keyed by
arbitrary `[]byte`). Vector and adjacency are **split** (pgvector/Lucene do the
same) so the write-heavy adjacency updates don't rewrite the immutable vector
(DELETE_UPDATE.md measured ~4× write-amp saving):

```
vmeta:<coll>:<idx>   1 record  → dim, metric, M, M0, Ml, efConstruction,
                                 efSearch, entryLabel, topLayer, count,
                                 nextLabel, deletedCount, version
vvec:<coll>:<idx>    label → raw vector (dim×f32, LE)            [immutable]
vadj:<coll>:<idx>    label → level + deleted-flag + per-layer neighbour labels  [churns]
vdoc:<coll>:<idx>    docId(bytes) → label                        [for delete/update by id]
```

- Label is big-endian so a cursor over `vadj`/`vvec` is in label order (bulk
  ops, compaction).
- Tombstone = a flag bit in the small `vadj` record (cheap rewrite; the `vvec`
  record stays).
