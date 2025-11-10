# Plan: Hybrid HNSW — RAM-resident layer 0, btree-backed, multiprocess-consistent

Status: **design / experimental** (branch `feat/vector-hybrid-l0`, off `feat/vector-index`).
Goal: keep the hot part of the HNSW graph — **layer 0 adjacency** (and, optionally, a
tier of vectors) — in RAM, while keeping the on-disk btree as the source of truth, and
keep the RAM mirror **consistent across processes** by reusing the machinery quarrydb
already uses to detect that another process changed the data/schema.

This is the "hybrid" we discussed: the all-btree index (current `internal/vindex`) is
reliable for multiprocess writes precisely because it has **no in-memory graph to keep
in sync**. This plan adds an in-memory graph *back* — but only layer 0, and only as a
**cache derived from the btree**, synchronized with the same page-1 counter + COW-publish
pattern as the index sketch. The btree remains the source of truth; the RAM mirror is
always reconstructible from it and is never the authority.

---

## 0. Why layer 0, and why this is worth it

Per the read-path map (`internal/vindex/search.go`):

- `Search` descends layers `topLayer..1` via `greedyClosest` (few nodes touched), then
  runs the **beam search at layer 0** (`searchLayer(ep, ef, 0)`), which is where the vast
  majority of work happens — `ef` (e.g. 64–256) candidates expanded, each expansion doing:
  1. one `:adj` read for the neighbour list (`adjBytesOf` → `adjNeighbors`),
  2. one `:vec` read **per neighbour** for the distance (`vecOf`),
  3. one more `:adj` read **per neighbour** for the tombstone check (`isDeleted`), *only
     when* `deletedCount > 0`.
- Measured earlier: search is **btree-read-bound** (~79% of CPU in btree tree-descent for
  `AppendValue`; distance only ~4.6%). So the win is in **eliminating btree reads at
  layer 0**, not in faster math.

Caching layer-0 **adjacency** removes the per-expansion `:adj` read and the per-neighbour
tombstone `:adj` read — roughly **2 of every 3 btree reads** in the layer-0 loop. Caching
**vectors** too (optional Tier-2, int8) removes the last one and makes layer-0 search
almost entirely RAM-resident.

Memory cost (the deliberate trade):
- adjacency mirror ≈ `N · M0 · 4 bytes` + per-node overhead. At `M0 = 32`: ~128 B/node →
  **~128 MB per 1M nodes** (plus map/slab overhead).
- optional int8 vector tier ≈ `N · dim` bytes → **~768 MB per 1M nodes @ dim 768** (vs
  ~3 GB float32). This is why int8 (already landed) is a prerequisite for the vector tier.

---

## 1. The mechanism we are reusing (and where it is NOT enough)

quarrydb already keeps a per-index **sketch** in RAM and synchronizes it across processes.
The relevant machinery (verified, with file:line):

- **Page-1 counters** (`internal/btree/db.go`): every committing write bumps
  `FileChangeCount`; DDL bumps `SchemaCookie`. A `ReadTx` reads both *at snapshot open*
  and exposes `IsDataStale()` / `IsSchemaStale()` (`db.go:1764`, `:1770`) by comparing the
  disk values to per-process cached `localFileChangeCounter` / `localSchemaCookie`.
- **`checkStale(tx)`** runs at the start of *every* top-level read and write tx
  (`db.go:288-326`, `:348-356`):
  - `IsSchemaStale` → `reconcileIndexSet` (rebuild index handles: add/drop/re-root).
  - `IsSchemaStale || IsDataStale` → `reloadSketches` + `UpdateLocalCounters(...)`.
- **Writer vs reader publish** (`db.go:381-397`, `collection.go:963-985`):
  - write tx (sole mutator under the btree write lock) reloads **in place** into the live
    sketch, then `storePubSketch(live)`;
  - read tx swaps a **fresh copy-on-write** snapshot via an `atomic.Pointer`
    (`idx.sketchPub`), so it can never clobber a concurrent in-process writer.
- **Rollback safety** (`db.go:412-432`): `resetUncommittedSketches` at write-tx begin
  rebases any dirty-but-uncommitted sketch back to the committed bytes.

**Why this is exactly the right trigger but an insufficient contract:**

The sketch is **advisory** — a stale or slightly-wrong sketch only changes *which index the
planner picks*, never query *results*. So "eventually consistent, atomically published" is
fine.

A layer-0 mirror is **load-bearing** — it is consulted to produce search results. Two new
hazards the sketch never has:

1. **Mirror ahead of the snapshot.** Labels are allocated monotonically; `:vec` records are
   written when a node is inserted. If a reader at btree snapshot `V` consults a mirror that
   already contains an edge to a label inserted at `V+1`, then `vecOf(thatLabel)` does a
   `:vec` read **that misses in snapshot `V`** → error / wrong result. A long-lived read tx
   in a process that is also writing is the canonical trigger.
2. **Mirror behind the snapshot.** Missing recent edges → silent recall loss (no error, just
   worse results). Less dangerous than (1) but still a correctness-of-quality bug.

So we keep the sketch's *trigger and publish* mechanics, but add a **strict snapshot-alignment
contract**: a transaction may only use a mirror whose logical version equals (or is replayable
to) its own btree snapshot version, and the system must always be able to fall back to a
pure-btree layer-0 search.

---

## 2. Core design

### 2.1 Source of truth stays in the btree

