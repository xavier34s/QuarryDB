# Plan: pluggable vector index modes — btree / hybrid / brute-force

Status: **design**, branch `feat/vector-hybrid-l0`.
Supersedes nothing; the hybrid internals are specified in `PLAN_HYBRID_L0.md` and are
executed as **Phase 2** here.

## Goal

Make the vector index strategy a first-class, per-index **mode**, so a user picks the
storage/latency/RAM trade-off that fits their collection:

| Mode | Index storage on disk | Write cost | Search cost | Extra RAM | Recall | Best for |
|---|---|---|---|---|---|---|
| **a. btree** (current) | full HNSW graph + vectors in btree namespaces | high (graph maintenance, read-heavy insert) | ~ANN, btree-read-bound | ~0 (btree page cache only) | approx | large sets, low RAM, multiprocess writes |
| **b. hybrid** | same as btree (btree = source of truth) | same writes + RAM mirror update | ~ANN, layer-0 reads served from RAM | layer-0 mirror (≈128 MB/1M @ M0=32) + optional int8 vec tier | approx (== btree) | read-heavy, RAM available, want max search RPS |
| **c. brute-force** | **none** (index is metadata-only: a declaration that a field is a vector) | **~0** (nothing to maintain) | O(N): scan docs, compute `_distance`, reuse SortIter | **~0** (no cache — pure) | **exact (100%)** | small/medium sets, max write throughput, min storage, or as the recall ground-truth |

Invariants across all modes (unchanged from today): **no btree-engine changes**;
multiprocess-safe; `-race` clean; default mode = btree (full back-compat for existing
indexes whose metadata has no `mode` field).

## The four phases (executed in order; commit per phase)

- **Phase 1 — modes scaffolding & backend abstraction.** The `VectorMode` enum, public
  API, persistence, validation, Stats, and a `vectorBackend` interface so the three modes
  are pluggable behind the existing query-pipeline integration. Only btree is real;
  hybrid routes to btree (no mirror yet), brute is implemented minimally (it's small).
- **Phase 2 — hybrid.** Implement the RAM layer-0 mirror per `PLAN_HYBRID_L0.md`
  (its sub-phases 0→4). The hybrid backend = btree backend + mirror.
- **Phase 3 — brute-force.** Flesh out the metadata-only backend + scan search (filter
  pushdown, exact top-k), incl. the optional int8 RAM vector cache.
- **Phase 4 — unified bench & comparison incl. RAM.** One harness sweeping
  mode × quantization × per-tx/batched, reporting RPS (insert/update/delete/search),
  recall (vs brute ground truth), on-disk size, and **heap RAM delta**, on local + p14 + hp.

---

## Phase 1 — modes scaffolding & backend abstraction

**Public API** (`index.go`):
```go
