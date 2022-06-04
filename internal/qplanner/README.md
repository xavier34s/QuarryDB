### Query Planner (`qplanner`)

The query planner builds an **iterator chain** that executes queries efficiently using a **Cost-Based Optimizer (CBO)** driven by frequency sketches for cardinality estimation.

---

### Architecture Overview

```
Query → BuildPlan (CBO) → Iterator Chain → Results
```

1. **Cost Estimation**: For each candidate index, estimate the number of matching documents using `IndexSketch` (xxhash-based frequency sketch) and compute the total query cost.
2. **Plan Selection**: Generate three candidate plans (FullScan, IndexSeek, IndexScan) and pick the one with the lowest cost.
3. **Execution**: The root iterator is called repeatedly via `Next()` to produce `(key, docId)` pairs.

`$text` and `$knn` queries go through their own cost-based selection
(`text_plan.go`, `knn_plan.go`) — see **Full-text and vector plans** below.

---

### Cost Model

Constants defined in `cost.go`:

| Constant | Value | Description |
|---|---|---|
| `CostIndexSeek` | 0.5 | Cost of a B-tree traversal to find a key (per bound/seek) |
| `CostDocFetch` | 3.0 | Cost of a random point lookup in the data B-tree (index → data) |
| `CostScanDoc` | 1.25 | Cost of reading one document on a full scan: sequential page walk plus decompress and decode to the point of rejection |
| `CostSeqRead` | 0.1 | Cost of a sequential cursor read per index entry |
| `CostFilter` | 0.5 | Cost of in-memory predicate evaluation |
| `CostSortSwap` | 0.25 | Cost of an in-memory sort swap (includes re-fetch overhead) |
| `DefaultRangeSelectivity` | 0.25 | Fraction for a range the planner cannot measure (SQLite's one-bound factor) |

`CostScanDoc + CostFilter` is half of `CostDocFetch + CostFilter`, so above 500
documents a filter matching under 50% of the collection is served from an
index. Measured on the index path against the scan, a random fetch costs about
3× a scanned document at ~700 B, 1.8× at 1 KB with twenty fields and about 1× at
4 KB; the model errs toward the index because a full scan chosen for a range
that turns out selective costs 10–20× while an index chosen for a broad one
costs 1.3–1.6× on small documents and nothing on 1 KB ones.

#### Selectivity Estimation

- **Equality** (`a = 1`): `P = sketch.Estimate(encodedValue) / TotalDocs`
- **Range** (`a > 5`): `f = Cursor.RangeFraction(bounds)` — the fraction of the
