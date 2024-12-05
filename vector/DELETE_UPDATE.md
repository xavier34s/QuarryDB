# Deletes, updates & the doc-id mapping — research + measurements

Branch: `btree-vector-search`. Companion to [README.md](./README.md). This note
answers: **how do deletes and updates affect HNSW performance, the arena layout,
and the btree storage — and how should a real quarrydb index link graph nodes
to documents?**

Everything below is backed by tests in this package (cited by name) so the
numbers are reproducible:

```
go test ./vector -run TestTombstoneLatencyReport -v   # latency/recall vs deleted fraction
go test ./vector -run TestHardDeleteCost -v            # tombstone vs O(N) hard delete
go test ./vector -run TestBtreeWriteAmplification -v   # bytes/records per insert/delete/update
go test ./vector -run TestDeleteCompactRAM -v          # RAM across delete -> compact
go test ./vector -run TestIDMapMemory -v               # doc-id mapping RAM
go test ./vector -run TestCompactVsRebuildRecall -v    # cheap compact vs full rebuild
```

---

## 1. What the production systems do (and why)

The original HNSW paper defines only **insert** and **search** — no deletion.
Every production engine bolts it on, and they nearly all converge on the same
design because of three structural facts:

- **HNSW edges are directed and there is no reverse index.** A node's adjacency
  list says who it points *at*, not who points *at it*. Truly removing a node
  means finding its in-neighbours, which needs a full-graph scan or a separate
  reverse structure. This one fact is why hard-delete is avoided.
- **The entry point is special** — delete it and search has no start; something
  must promote a replacement.
- **Removing a node can fragment the graph**, stranding nodes (out-edges but no
  in-edges) and dropping recall.

| System | Delete | Update | Repair / reclaim |
|--------|--------|--------|------------------|
| hnswlib | soft tombstone, no repair | delete+reinsert (`replace_deleted`) | periodic full rebuild |
| FAISS | **unsupported** for HNSW | — | rebuild |
| Qdrant | soft + filter | delete+reinsert | **Vacuum rebuilds a segment at `deleted_threshold=0.2`** (≥1000 vecs), online via proxy |
| Weaviate | tombstone | delete+reinsert | async cleanup that **scans all nodes** to find in-neighbours and reconnect |
| Milvus | soft bitset, skip at query | delete+reinsert | compaction copies live → new segment, **rebuilds HNSW** |
| pgvector | MVCC dead tuple | delete+insert | 3-pass VACUUM repairs in place; REINDEX past ~20% |
| Vespa | **real-time in-place mutation** | in-place | none — pays insert-cost per mutation |

**Common patterns:** soft-delete is the default everywhere but Vespa; tombstoned
nodes are still *traversed* during search (excluded only from results) until
cleanup; updates are delete+reinsert; a **~20% deleted fraction** is the usual
rebuild trigger; repeated updates erode the graph (hnswlib: **3–4% unreachable
points and ~3% recall loss after 3000 update iterations on SIFT**), so periodic
rebuild is the universal cure; write amplification scales with **M** (≈ M…M²
adjacency edits per delete/update).

Sources: HNSW paper (arxiv 1603.09320); hnswlib issues #4/#275/#321; "Enhancing
HNSW for Real-Time Updates" (arxiv 2407.07871); Qdrant optimizer docs; Weaviate
`hnsw/delete.go`; Milvus delete/compaction blog; pgvector VACUUM docs; Vespa
approximate-nn docs.

This package implements the consensus design: **tombstone + filtered search +
threshold-triggered Compact/Rebuild**, plus a hard-delete variant kept only to
measure what the tombstone path avoids.

---

## 2. What deletes cost *this* arena layout

`FlatHNSW` stores vectors in one contiguous slab and adjacency in one
append-only `[]uint32` arena with **variable-length per-node blocks**
(`M0 + L*M`, L = node level). Two consequences specific to that layout:

- **No id reuse without Compact.** A freed dense id can't be handed to a new node
  of a different level — its old adjacency block is the wrong size. So a delete
  cannot be a simple free-list slot; reclamation means rewriting the arenas.
- **Hard delete must scan the whole adjacency arena** to find in-edges (no
  reverse index), exactly the production problem.

Both push toward **tombstones** (`deleted` bit + drop the key from the lookup
map; O(1)), with periodic **Compact** (rebuild arenas keeping live nodes, remap
ids) or **Rebuild** (full re-insertion).

### Measured: tombstone delete vs hard delete — `TestHardDeleteCost` (20 000 × 128d)

| operation | ns/op |
|-----------|------:|
| tombstone `Delete` | **99** |
| `DeleteHardRepair` (full-arena scan) | 250 612 |

**~2530× slower**, and the gap *grows with index size* (the scan is O(N·degree)).
This is the empirical reason production HNSW never hard-deletes inline.

### Measured: search cost vs deleted fraction — `TestTombstoneLatencyReport` (20 000 × 64d, ef=64)

| state | search ns/op | recall@10 (live set) |
|-------|------:|------:|
| 0% deleted | 37 509 | 0.819 |
