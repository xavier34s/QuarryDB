# Page-Integrity Codec

## Overview

quarrydb ships a no-encryption page-checksum codec that stamps an
**XXH3-128** hash into the trailer of every page and verifies it on
read. The user-facing API (`quarrydb.IntegrityConfig`) is uniform
across two distinct on-disk mechanisms:

| Mode | Trailer (16 B / page) | Detection | Bypass-able |
|---|---|---|---|
| Plain (no codec) | — | — | — |
| Checksum (`cksumCodec`) | XXH3-128 of body | hash recompute + compare | yes (rewriting page recomputes) |
| AEAD (`aesCodec` / `chachaCodec`) | tag + nonce (+ pad) | Poly1305 / GCM auth tag | no (cryptographic) |

Conceptually mirrors SQLite's
[`cksumvfs`](https://sqlite.org/cksumvfs.html) extension, generalized
so encrypted DBs surface identical observability for free.

## Why XXH3-128 (not Fletcher)

cksumvfs uses an 8-byte Fletcher-style sum at byte offset
`pageSize - 8`. We diverge:

- **Trailer is 16 bytes** (matches the existing AEAD codecs' alignment
  invariant — `Codec.Overhead()` is a multiple of 16). The hash uses
  all 16 bytes (`XXH3-128`), no zero pad.
- **Algorithm is XXH3-128** (`github.com/zeebo/xxh3`):
  - ~30 GB/s SSE2/NEON throughput vs Fletcher's ~3-5 GB/s; effectively
    free at typical write rates.
  - Passes the SMHasher quality suite; 128-bit collision resistance is
    overkill for non-adversarial bit-rot detection.
  - SIMD-accelerated assembly for amd64/arm64; pure-Go fallback exists.

We are not bit-compatible with stock cksumvfs. The format-compat
question only matters for cross-runtime debugging via vanilla SQLite,
which is not a real workflow for quarrydb files.

## On-disk layout

For every page in the file:

```
[ ........... body ........... ][ XXH3-128 trailer (16 B) ]
^ start                          ^ pageSize - 16             ^ pageSize
```

`XXH3-128(body)` is stored as `Lo (uint64 LE) || Hi (uint64 LE)`.

### Page-1 header gap (limitation)

`encryptPageWithCodec` (`codec.go:98-127`) preserves the first 100
bytes of page 1 (the SQLite-format DB header) as a plaintext prefix
and only passes `src[100:]` to the codec. So:

- Pages 2+: hash range is `[0..pageSize-16]`.
- Page 1:   hash range is `[100..pageSize-16]`.

**The first 100 bytes of page 1 are NOT covered by the per-page
checksum.** SQLite-format invariants there (magic bytes, page-size
sanity, salt, etc.) are validated separately by `dbHeader.deserialize`
