# Plan: vector search inside the common query pipeline

Branch `feat/vector-index`. Supersedes the standalone `Collection.VectorSearch`
API with a first-class query path so vector search composes with filters, sort,
limit, and the `_distance` virtual field — driven from `Find(...)`.

Target API:

```go
// minimum — implicit sort by distance, distance exposed on the iterator
iter := coll.Find(`{"chunkVector": [1,2,3]}`).Iter(ctx)
for iter.Next() {
    _ = iter.Doc()
    _ = iter.Distance()
}

// maximum — _distance as a filterable/sortable virtual field, plus normal filters
iter := coll.Find(`{"chunkVector": [1,2,3], "_distance": {"$gt": 0.5}, "lang": "en"}`).
    Sort("_distance,name").Iter(ctx)
for iter.Next() { _ = iter.Doc() }
```

Design directives (from the brief): **(1)** drop the result heap; **(2)** add a
vector iterator to qplanner; **(3)** CBO detects a vector query and initialises
the iterator, exposing a virtual `_distance`; **(4)** sort by `_distance` (simple)
or a given sort (advanced) using the existing optimised `SortIter`; **(+)** apply
additional (non-vector) filters when present.

All file:line anchors below are from the current tree.

---

## The keystone: `_distance` as an injected virtual field

`SortIter` (`internal/qplanner/sort_iter.go:145`) and `FilterIter`
(`filter_iter.go`) only read **real document fields** via `doc.Get(path...)` on
the parsed `*anyenc.Value`. There is no virtual-field hook today.

Solution: make `_distance` a *real* field on the **in-flight parsed document**.
When a vector result's doc is materialised, set `_distance` on the
`*anyenc.Value` (via an arena) before it flows downstream. Then:

- `{"_distance": {"$gt": 0.5}}` → the existing `Comp.Ok` reads `_distance` like
  any field. **Zero changes to FilterIter.**
- `Sort("_distance,name")` → `SortField.AppendKey` reads `_distance` then `name`.
  **Zero changes to SortIter.**

Because `SortIter` re-fetches docs by id on output (it clears `Plan.DocParsed`,
`iterator.go:48`/`sort_iter.go`), the distance must survive a re-fetch. So we
also keep a per-query **sidecar**:

```
Plan.Distances  map[string]float32   // docId(string) -> distance, set by VectorIter
```

A single doc-materialisation hook injects `_distance` from the sidecar every time
a vector-query doc is parsed (initial fetch, SortIter buffering, and the
`planIterator.Doc()` re-fetch). The sidecar also backs `iter.Distance()`.

`_distance` is a reserved field name: the planner never matches it to a real
index; it only exists for vector queries.

---

## A. Detection (CBO stage, in `query.go` where vindexes are known)

Vector indexes live in `collection.vindexes` (not in qplanner). `Find().Iter()`
(`query.go:116`) already loads indexes and builds `PlanParams`. Add a pre-plan
scan there:

1. Walk the parsed top-level filter (the `And` of `Key→Comp`). For each clause
   `Key(field) → Comp(Eq, arrayValue)` where `field` has a **vector index** and
   `arrayValue` is a numeric array of the index dim → this is the vector clause.
2. Extract the query vector `[]float32` from the array value (trivial here — we
   have the parsed `*anyenc.Value`, no need to decode index bytes).
3. Build the **residual filter** = the original filter minus the vector clause
