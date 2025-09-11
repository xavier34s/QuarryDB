# Research: IVF-PQ / IVF-OPQ / residual-PQ as a btree-native vector index

> Status: IVF-PQ as designed here shipped and was then removed; IVF-SQ (the "second
> flavour" in Phase 3) is the IVF mode. At equal recall it built, wrote and searched
> faster, was smaller and used less RAM; the measurements are kept below and in
> docs/vector-engine.md. The btree layout, closure and drift/rebuild design carry
> over unchanged.

Original status: **research / design** (branch `feat/vector-ivfpq-btree`).
Question posed: *instead of HNSW, evaluate the IVF-PQ family (IVFPQ, IVF-OPQ, residual/additive-PQ
hybrids) — the hypothesis being that these algorithms fit quarrydb's btree far better than a graph.*

**Verdict up front: the hypothesis is correct.** HNSW search is a chain of *dependent random
point-lookups* (one btree root-to-leaf descent per graph neighbour). IVF search is *a handful of
independent contiguous range scans* — exactly one `Cursor.Seek` + sequential `Cursor.Next()` per
probed cell. A SQLite-derived pager is built for the latter and actively hostile to the former. The
read path is the easy win; the genuinely hard part of going IVF is **index maintenance under churn**
(centroid drift), and the bulk of this doc's design effort goes there.

> Terminology note: the request listed "VFPQ". There is no published method by that name — it is a
> transposition of **IVFPQ** (FAISS `IndexIVFPQ`: a coarse IVF quantizer + product quantization of
> the per-cell residual). "IVFOPQ" = IVF + OPQ rotation + PQ. "Residual PQ hybrids" = the
> additive/residual-quantizer family (RQ/AQ/LSQ). All three are the same FAISS IVF+(O)PQ/AQ line and
> are treated as one family here.

---

## 1. Why HNSW fights the btree (the problem we are escaping)

This is not speculation — it is already documented in our own tree:

- `docs/vector-search.md` and `internal/vindex/search.go`: layer-0 beam search expands `ef`
  candidates, and **each expansion does one `:adj` read for the neighbour list, then one `:vec` read
  *per neighbour* for the distance, then (when tombstones exist) one more `:adj` read *per neighbour***.
- `vector/PLAN_HYBRID_L0.md` §0 records the measurement verbatim: *"search is btree-read-bound
  (~79% of CPU in btree tree-descent for `AppendValue`; distance only ~4.6%)."* The entire Hybrid-L0
  plan — an in-RAM mirror of layer-0 adjacency, a `:l0log` delta journal, a cross-process version
  ring, COW publish — **exists solely to claw back btree reads that HNSW's access pattern forces.**

The root cause is structural. HNSW assumes *O(1) random neighbour access*, which is true in RAM and
false through a pager. Each hop is:

```
Get(:adj[node])  -> decode neighbours -> for each nbr: Get(:vec[nbr]) ; Get(:adj[nbr])
```

Every `Get` is a fresh root-to-leaf btree descent to a **scattered** key, and the *next* descent
depends on the *result* of the previous one — so readahead, page prefetch, and range locality all
miss. Coleman et al. (NeurIPS '22) wrote a whole paper on reordering HNSW nodes for cache locality
*because* this access pattern "frequently evicts useful data from cache." The Hybrid-L0 mirror is a
real, careful fix — but it is fundamentally *re-adding an in-RAM graph that the all-btree design
deliberately removed*, with all the cross-process-consistency machinery that re-entails.

IVF sidesteps the problem instead of mitigating it.

---

## 2. The algorithm family, concretely

### 2.1 Product Quantization (PQ) — the compression primitive

Split a `D`-dim vector into `M` contiguous sub-vectors of dim `D/M`; quantize each against its own
codebook of `K=256` centroids (1 byte each). Code = **M bytes**. Codebook = `M·256·(D/M) = 256·D`
floats (independent of M). For `D=768, M=96`: 96-byte codes (32× smaller than 3072-byte f32), 768 KB
of codebook.

**Asymmetric Distance Computation (ADC)** is the property that makes it fast and btree-friendly. The
query is *not* quantized. Per query, precompute one lookup table:

```
LUT[m][j] = distance(query_sub_m, centroid[m][j])     // M × 256 floats, built once per query
```

Then every candidate's approximate distance is `Σ_{m<M} LUT[m][code[m]]` — **M table lookups + M-1
adds, no multiplies, and no access to the candidate's full vector.** This is the key: scoring a cell
member touches *only its M-byte code*, never the 3 KB vector. So an IVF cell can be a dense run of
96-byte codes that we stream sequentially and score in L1 cache.

### 2.2 IVF — the partition that becomes a range scan

A coarse k-means quantizer with `nlist` centroids partitions space into Voronoi cells. Each vector is
assigned to its nearest centroid; the cell's *inverted list* holds its members. A query finds the
`nprobe` nearest centroids and scans **only those lists**. FAISS sizing: `nlist ≈ 4–16·√N`; `nprobe`
is the single recall/speed dial (SIFT1M `IVF4096,PQ32`: nprobe 1 → ~30% recall in ~136 µs; nprobe 8 →
~74% in ~729 µs). For our 10K–10M range that's `nlist` from a few hundred to ~65536.

### 2.3 IVFPQ — PQ on the *residual* (the standard combination)

Encode `r = x − centroid(x)`, not `x`. Residuals are small and centred, so PQ distortion drops sharply
for the same M-byte budget. At query time the per-cell LUT is built from the query *residual*
`q − centroid_i` for each probed cell `i`. Memory ≈ `M bytes + id`. FAISS `IVF256,PQ32` on 1M vecs ≈
40 MB total vs 520 MB flat.

### 2.4 The recall ladder (what to store in each code byte)

From the residual-quantization research, ranked by **recall-per-byte** at a fixed code size:

| Method | Recall/byte | Per-query scoring | Encode cost | Notes |
|---|---|---|---|---|
| plain **PQ** | baseline | O(M) clean LUT | cheapest (M closed-form argmins) | the stepping stone |
| **OPQ**+PQ | +4–5% recall@10 @64-bit | O(M) LUT + 1 query rotation | + learn one `D×D` rotation | rotation balances subspaces |
| **ScaNN** anisotropic PQ | best *for cosine/IP*, ~free at query | O(M) LUT (identical to PQ) | PQ-class (anisotropic codebook update) | only changes codebook *training* |
| **RQ** (residual/additive) | better than OPQ, esp. small codes | O(M) LUT for IP; +stored norm for L2 | beam search (much costlier) | sum of M full-D codewords |
| **AQ / LSQ** | best | O(M)/O(M²) | simulated annealing (costliest) | rarely worth the encoder complexity |

**Recommendation for a pure-Go, no-heavy-SIMD implementation:** ship **plain PQ first**, then upgrade
the *codebook-training* step to **ScaNN-style anisotropic weighting** — because our vectors are
cosine/dot embeddings (the exact regime where the anisotropic score-aware loss pays off), and it keeps
PQ's clean `O(M)` LUT and 1-byte-per-subspace argmin encode (no beam search). **OPQ** (one extra matrix
multiply at encode and query) is a cheap optional recall bump. **RQ/AQ/LSQ** are a *later* phase only if
a tiny fixed byte budget makes their recall edge worth the iterative encoder — and even then, RQ before
LSQ/AQ, with an 8-bit stored norm for the L2 distance term (avoid the O(M²) cross-term path).

### 2.5 Re-ranking — how IVFPQ reaches high recall (and why we're well-positioned)

PQ distance is approximate, so the standard pattern is two-stage: IVFPQ returns the top `k_factor·k`
candidates by ADC distance, then **re-rank the survivors by *exact* distance using full-precision (or
int8) vectors.** This recovers most of the quantization recall loss; the residual loss is then
dominated by IVF's `nprobe`, not by PQ.

**We already store the exact vectors.** The `:vec` namespace holds the full f32 (or int8) vector per
label, and `internal/vindex/distance.go` already has the SIMD L2/cosine/dot kernels and the int8
codec. Re-rank is "fetch `:vec[label]` for the ~`k_factor·k` survivors and run the existing kernel" —
a tiny, bounded number of point lookups (not the per-neighbour-per-hop storm HNSW pays).

---

## 3. Why IVF *is* a btree (the core fit)

The btree already exposes the exact primitive (`internal/btree/btree.go`): `Cursor.Seek(key)`,
`Cursor.Next()`, `Cursor.Value()`, `Cursor.Valid()`. Key an inverted list so that one cell is a
**contiguous lexicographic key range**:

```
key   = listID (uint32 big-endian) || label (uint32 big-endian)
value = pq_code[M]   (+ optional norm byte for RQ-L2)
```

Big-endian `listID` makes all members of a cell adjacent; appending `label` gives a stable secondary
order *inside* the cell (useful for merge-intersecting against a pre-filter's label set). A query is
then literally:

```go
for _, listID := range nprobeNearestCells(q) {        // few; from the in-RAM coarse centroids
    c.Seek(u32be(listID))                              // one descent
    for c.Valid() {
        k, _ := c.Key(); if listPrefix(k) != listID { break }
        code, _ := c.Value()
        dist := adc(lut[listID], code)                 // M lookups + adds, code-only
        heap.push(label(k), dist)
        c.Next()                                       // sequential, page-local
    }
}
// then re-rank heap's top k_factor·k by exact :vec distance
```

`nprobe` cells = `nprobe` independent `Seek`+sequential-`Next` scans. No dependent-read chain; the
cells to scan are known up front from the coarse centroids, so the pager can prefetch and every code
in a leaf page is consumed before moving on. This is the access pattern the pager was built for, and
it is *exactly* what HNSW cannot offer.

**Hot RAM set collapses too.** HNSW wants the whole graph adjacency resident for speed (the Hybrid-L0
mirror). IVFPQ needs only the coarse centroids hot: `nlist·D·4` bytes — e.g. `nlist=4096, D=768` →
~12 MB, **independent of N**. The PQ codes (96 B/vec) are small enough that even 10M vectors is ~960 MB
on disk and streams through the page cache a leaf at a time. Optionally mirror the codes in RAM later
(a flat `N·M`-byte slab, pointer-free) for a pure-RAM scan — but that's an optimization, not a
correctness dependency, and it's *vastly* simpler than mirroring a mutable graph (no adjacency, no
`:l0log`, no version ring — just an append-mostly byte slab keyed by label).

This is what real disk-first systems converge on: pgvector IVFFlat walks a per-list page chain
sequentially ("basically sequential" vs HNSW's "more random"); **Lance/LanceDB IVF_PQ** stores exactly
