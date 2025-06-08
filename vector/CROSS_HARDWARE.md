# Cross-hardware results (vectorbench)

Branch `btree-vector-search`. Produced by the self-contained `cmd/vectorbench`
binary (static, no-CGO) copied to three linux/amd64 machines and run with the
**disk-backed** index, **twice** per machine (build+persist, then cold
reopen-from-disk). All runs: `n=20000`, `dim=768`, cosine, ef=64, k=10.

> **UPDATE (post-migration).** Distance now runs through `internal/simd` (vendored
> weaviate asm: AVX2/AVX512 + NEON/SVE + pure-Go fallback), not `vek`. The
> no-AVX2 box (`hp`) now dispatches to the **pure-Go unrolled kernel** (~682 ns vs
> vek's ~870 ns at dim768 — the "Actionable" item below, done), and **arm64 now runs
> NEON** instead of scalar: on an 8-core M-series Mac, HNSW btree-int8 build went
> **806 → 2991/s (~3.7×)** and p50 **4.64 → 1.37 ms**, recall unchanged — the lift
> spans every mode since vek had no ARM SIMD at all. A fuller four-machine matrix
> over all index modes (incl. the int8 byte kernel) lives in `docs/vector-engine.md`
> and `quarrydb-vector/RESULTS.md`.

```
go build -o vectorbench ./cmd/vectorbench
./vectorbench -n 20000 -dim 768 -db ~/vb.db      # run 1: build + persist
./vectorbench -n 20000 -dim 768 -db ~/vb.db      # run 2: cold reload from disk
```

## Machines

| host | cores | RAM | **SIMD (AVX2+FMA)** |
|------|------:|----:|:-------------------:|
| local | 32 | — | **yes** |
| p14 | 16 | 28 GiB | **yes** |
| hp | 48 | 121 GiB | **NO** |

## Distance kernel (L2, dim 768, ns per comparison)

| host | scalar | unrolled | SIMD (vek) | SIMD speedup |
|------|-------:|---------:|-----------:|-------------:|
| local | 277 | 152 | **20** | 13.6× |
| p14 | 547 | 291 | **36** | 15.2× |
| hp | 866 | 608 | **685** | **1.3×** |

