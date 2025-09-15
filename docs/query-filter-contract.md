# Query filter contract

The `query` package guarantees, for every `Filter` produced by `ParseCondition`
or the exported constructors (`NewComp`, `NewCompValue`, `NewInValue`):

1. **Build once, reuse concurrently.** A built filter is immutable. It may be
   shared by any number of queries running in parallel; `Ok` and `IndexBounds`
   take no locks and never mutate filter state. Corollary for hand-constructed
   filters: do not mutate exported fields (`Comp.EqValue`, `In.Values`) after
   the filter has been handed to a query.

2. **Alloc-free evaluation.** `Ok` performs zero heap allocations once the
   per-query `*syncpool.DocBuffer` is warm. Per-document scratch lives in that
   buffer (one per executing query), never in the filter.

3. **Read-only bound bytes.** `IndexBounds` may return bounds whose
   `Start`/`End` alias filter-owned memory (`Comp.EqValue`, `In`'s interned
   keys, the static type-edge table). These slices are clipped to
   `cap == len`, so planner bound-extension appends
   (`AdjustBoundsForNonUnique`, `padForwardBounds`, `padReverseBounds`)
   reallocate instead of writing into memory shared across queries. Code
   consuming bounds must never write `Start`/`End` in place.

4. **Two bound channels.** `Filter.IndexBounds` is the WIDE channel: a sound
   over-approximation (superset of every matching doc's index entries) —
   `And` keeps a single same-field conjunct, never an intersection, which is
   what keeps array/multi-key seeks correct. `IndexBounds` itself keeps the
   first contributing conjunct; `ConjunctBounds` (query/tight_bounds.go)
   enumerates each conjunct's own bounds so the planner can seed the seek
   with whichever its statistics rate most selective — every one is a sound
   seek range on its own.
   `TightIndexBounds` (query/tight_bounds.go) is the TIGHT channel: same-field
   conjuncts interval-intersected via `Bounds.Intersect`, plus an explicit
   `empty` flag for provably-empty value sets. Tight bounds are safe for cost
   estimation on an index whose entries do not outnumber its documents, and
   for seeks/emptiness decisions only where fan-out entries provably cannot
   exist (pk namespace, scalar-proven indexes) or where the conjuncts are
   bound to one element by a value-form `$elemMatch` (item 15) — see the
   `TightIndexBounds` doc comment. Rules 1-3 apply to both channels.

Pinned by `query/filter_contract_test.go`: `TestFilterConcurrentReuse` (run
under `-race`), `TestFilterOkAllocFree`, and
`TestIndexBounds_FilterOwnedBytesAreCapped`; the tight channel additionally by
`query/tight_bounds_test.go` (`TestTightIndexBounds_CapClipped`,
`TestTightIndexBounds_SubsetOfWide`).

Note: the contract covers filters only. `Sort`/modifier values are cheap to
build per query and carry no such guarantee.

5. **Source filters do not evaluate.** `Text` and `Knn` are SOURCE filters:
   matching is performed by an index scan the executor builds, not by `Ok`.
   Their `Ok` is a fail-direction choice, not a predicate: `Text.Ok` returns
   `true` unconditionally (fail-open), `Knn.Ok` returns `false` (fail-closed —
   a leaked `$knn` must match nothing rather than everything, because the
   query verbs include `Delete`). External consumers that post-filter by
   calling `Filter.Ok` directly (the subscription pattern) MUST reject filters
   containing either — detect them with `query.ContainsSourceFilter` (walks
   the whole tree).

   Corollary for CUSTOM `Filter` implementations: **never embed a source
   filter inside one.** The detection/rejection walks descend only the
   package's own node types (`And`/`Or`/`Nor`/`Not`/`Key`, value and pointer
   forms alike) — a foreign type is structurally opaque, so an embedded `Knn`
   silently matches nothing (fail-closed inherited through a pass-through
   wrapper) and an embedded `Text` silently matches everything, on every
   verb, `err == nil`. A custom filter that INVERTS its inner `Ok` reflects
   fail-closed into match-all, exactly like `Not` would — that is arbitrary
   user matching code, outside what any walk can guard. Pinned by
   `TestKnn_InsideCustomFilterFailsClosed` in the `quarrydb-tests`
   repository.

6. **`TypeVectorF32` is not orderable (Rule V).** In `Comp`, an ordering op
   (`$gt`/`$gte`/`$lt`/`$lte`) evaluates to `false` whenever either side is a
   packed vector — including vector-vs-vector, which is stricter than item 13's
   bracketing. `$eq` is byte equality, `$ne` its negation. The parser
   additionally rejects an ordering op whose OPERAND is a `$vector` literal
   (`ErrVectorNotOrderable`), which also keeps it out of `$not`. Consequence
   (item 13 again): `{"v":{"$not":{"$gt":1}}}` matches a vector-valued `v` —
   `$not` of an unsatisfiable comparison is true.

