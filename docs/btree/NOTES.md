# SQLite C vs Go B-tree: Drift Analysis & Known Limitations

This document is a comprehensive comparison between the original SQLite C implementation
(btree.c, pager.c, wal.c, pcache.c, pcache1.c, btreeInt.h) and the Go B-tree
implementation in this package. Each drift is marked as:

- **Intentional** -- A deliberate design decision
- **Structural** -- An architectural difference
- **Missing** -- Feature not implemented
- **Divergent** -- Different approach to the same problem

---

## 1. Cell Format -- Leaf Cells

### SQLite (Index B-tree Leaf)

In `fillInCell()` (btree.c:7059), for index B-trees (`!pPage->intKey`):

```c
nSrc = nPayload = (int)pX->nKey;
pSrc = pX->pKey;
nHeader += putVarint32(&pCell[nHeader], nPayload);
```

Layout: `[varint(nPayload)] [payload_local] [4-byte overflow_ptr?]`

SQLite index B-trees are **key-only**: there is a single varint encoding the
total payload size, and the entire payload is treated as "the key". There is no
separate value field.

### Go (Leaf Cell)

In `writeLeafCell()` / `writeLeafCellOverflow()` (btree.go):

```go
pos += putVarint(buf[pos:], uint64(len(key)))
pos += putVarint(buf[pos:], uint64(len(value)))
copy(buf[pos:], key)
copy(buf[pos+len(key):], value)
```

Layout: `[varint(keyLen)] [varint(valLen)] [key||value] [4-byte overflow_ptr?]`

The Go implementation uses **two varints** (keyLen, valLen) because it implements
separate key/value semantics (e.g., `Put(docId, encodedDocument)`). Both lengths
are always fully on-page, so overflow detection remains I/O-free.

<a id="old-drift-leaf-cell-two-varint-keyvalue-format"></a>
### Drift

**Severity:** low

| Aspect | SQLite Index B-tree | Go Implementation |
|--------|-------------------|-------------------|
| Header varints | 1 (nPayload) | 2 (keyLen, valLen) |
| Value storage | No separate value | Separate key and value |
| Overflow blob | Single payload blob | Concatenated (key\|\|value) blob |
| Min cell overhead | 1 varint | 2 varints (1 extra byte for zero valLen) |

**Classification: Intentional** -- The Go implementation needs key/value semantics
that SQLite's index B-trees don't provide. The two-varint format adds minimal
overhead (1 byte for key-only entries where valLen=0).

---

## 2. Interior Cell Format

### SQLite (Index B-tree Interior)

Interior cells in SQLite index B-trees:

```
[4-byte leftChild] [varint(nPayload)] [key_local] [4-byte overflow_ptr?]
```

The single varint is `nPayload` (the total key size). Interior cells are key-only
(same as leaf cells for index B-trees). The overflow formula is the same as for
leaf cells, using `maxLocal`/`minLocal` from `BtShared`.

### Go (Interior Cell)

In `parseInteriorCell()` / `writeInteriorCell()` (btree.go):

```
[4-byte leftChild] [varint(keyLen)] [key_local] [4-byte overflow_ptr?]
```

Interior cells use a single varint (keyLen). No value is stored in interior cells.

---

## 3. Overflow / Local Payload Size Formula

### SQLite

From btree.c:3437-3440 and the surplus calculation at btree.c:1192-1204:

```c
pBt->maxLocal = (u16)((pBt->usableSize-12)*64/255 - 23);
pBt->minLocal = (u16)((pBt->usableSize-12)*32/255 - 23);
pBt->maxLeaf  = (u16)(pBt->usableSize - 35);
pBt->minLeaf  = (u16)((pBt->usableSize-12)*32/255 - 23);

// Surplus calculation:
minLocal = pPage->minLocal;
maxLocal = pPage->maxLocal;
surplus = minLocal + (pInfo->nPayload - minLocal) % (pBt->usableSize - 4);
if (surplus <= maxLocal) {
    pInfo->nLocal = surplus;
} else {
    pInfo->nLocal = minLocal;
}
```

SQLite has **two sets** of local payload limits:
- **Table B-trees** (intKey): use `maxLeaf` / `minLeaf`
- **Index B-trees** (non-intKey): use `maxLocal` / `minLocal`

### Go

From page.go:

```go
func maxLocalPayload(usableSize int) int {
    return ((usableSize - 12) * 64 / 255) - 23
}
func minLocalPayload(usableSize int) int {
    return ((usableSize - 12) * 32 / 255) - 23
}
func localPayloadSize(totalPayload, usableSize int) int {
    maxLocal := maxLocalPayload(usableSize)
    if totalPayload <= maxLocal { return totalPayload }
    minLocal := minLocalPayload(usableSize)
    ovflUsable := overflowPageUsable(usableSize)
    surplus := minLocal + (totalPayload-minLocal)%ovflUsable
    if surplus <= maxLocal { return surplus }
    return minLocal
}
```

<a id="old-drift-index-only-local-payload-no-maxleaf-minleaf"></a>
### Drift

**Severity:** low

| Aspect | SQLite | Go |
|--------|--------|-----|
| maxLocal (index) | `(usableSize-12)*64/255 - 23` | `(usableSize-12)*64/255 - 23` |
| minLocal (index) | `(usableSize-12)*32/255 - 23` | `(usableSize-12)*32/255 - 23` |
| maxLeaf (table) | `usableSize - 35` | Not applicable (no table B-trees) |
| minLeaf (table) | `(usableSize-12)*32/255 - 23` | Not applicable |
| Surplus formula | Identical | Identical |

**Classification: Structural** -- The formulas are identical for index B-trees. The
Go implementation only has index-style B-trees and therefore only implements the
`maxLocal`/`minLocal` pair. The `maxLeaf`/`minLeaf` pair (for table B-trees) is
absent because Go does not implement table B-trees.

---

## 4. Binary Search on Leaf Pages

### SQLite

In `sqlite3BtreeIndexMoveto()` (btree.c:6024-6203):

1. Fast path: 1-byte varint fits entirely on page -> compare directly
2. Fast path: 2-byte varint fits entirely on page -> compare directly
3. Slow path: overflow -> allocate buffer, call `accessPayload()` to read full key,
   then compare using `sqlite3VdbeRecordCompare()` (structured record comparison)

SQLite uses **record format comparison** (`xRecordCompare`), not raw byte comparison,
because index keys are serialized SQL records with type headers.

SQLite also has cursor position optimizations: if the cursor is already on the last
page, it can skip the root-to-leaf traversal.

### Go

In `searchLeafPage()` / `searchLeafWithOverflow()` (btree.go):

1. `searchLeafPage()`: Fast path for non-overflow cells. Reads keyLen and valLen
   varints, extracts key bytes, uses `bytes.Compare()`.
2. `searchLeafWithOverflow()`: Checks if `totalPayload > maxLocal`. If the key
   overflows:
   - First tries a **prefix comparison** using only the local key bytes
   - Only reads the full overflow key if the prefix comparison is inconclusive
   - Uses `leafFullKey()` to reconstruct the complete key from overflow pages

<a id="old-drift-binsearch-rawbytes-prefix-no-overflow-cache"></a>
### Drift

**Severity:** medium

| Aspect | SQLite | Go |
|--------|--------|-----|
| Comparison function | Record-format comparison (`xRecordCompare`) | Raw byte comparison (`bytes.Compare`) |
| Overflow handling | Always reads full key via `accessPayload()` | Prefix comparison first, then full read |
| Overflow page cache | `BtCursor.aOverflow[]` caches overflow page numbers | No overflow page cache |
| Cursor optimization | Skip-to-last-page optimization | `SeekNear` with leaf reuse |
| Two varints | Reads 1 varint (nPayload) | Reads 2 varints (keyLen, valLen) |

**Classification: Divergent** -- The Go implementation's prefix-comparison optimization
for overflow keys is novel and avoids I/O in many cases. SQLite always reads the full
key for overflow cells. However, SQLite's overflow page number cache (`aOverflow[]`)
amortizes repeated overflow reads on the same cursor, which Go lacks. The comparison
function itself is fundamentally different: SQLite compares structured records, Go
compares raw bytes.

---

## 5. Page Header Format

### Database File Header (First 100 bytes of page 1)

Both implementations follow the same 100-byte layout:

| Offset | Size | SQLite | Go |
|--------|------|--------|-----|
| 0 | 16 | `"SQLite format 3\000"` | `"quarrydb v2\000"`, zero-padded (reads also accept the legacy `"BTree format 1\000"`) |
| 16 | 2 | Page size | Page size |
| 18 | 1 | File format write version | File format write version |
| 19 | 1 | File format read version | File format read version |
| 20 | 1 | Reserved space | Reserved space |
| 21 | 1 | Max embedded payload frac (64) | Max embedded payload frac (64) |
| 22 | 1 | Min embedded payload frac (32) | Min embedded payload frac (32) |
| 23 | 1 | Leaf payload frac (32) | Leaf payload frac (32) |
| 24 | 4 | File change counter | File change counter |
| 28 | 4 | Database size in pages | Database size in pages |
| 32 | 4 | First freelist trunk page | First freelist trunk page |
| 36 | 4 | Total freelist pages | Total freelist pages |
| 40 | 4 | Schema cookie | Schema cookie |
| 44 | 4 | Schema format number | Schema format number |
| 48 | 4 | Default page cache size | Default page cache size |
| 52 | 4 | Largest root B-tree page (auto-vacuum) | 0 (unused) |
| 56 | 4 | Text encoding | Text encoding |
| 60 | 4 | User version | User version |
| 64 | 4 | Incremental vacuum mode | 0 (unused) |
| 68 | 4 | Application ID | Application ID |
| 72 | 16 | Reserved (zero) | KDF salt (16 B when encrypted; else zero) |
| 88 | 4 | Reserved (zero) | Reserved (zero) |
| 92 | 4 | Version-valid-for | Version-valid-for |
| 96 | 4 | SQLite version number | 1 (hardcoded) |

<a id="old-drift-db-file-header-magic-version-salt-vacuum"></a>
### Drift

**Severity:** low

| Aspect | SQLite | Go |
|--------|--------|-----|
| Magic string | `"SQLite format 3\000"` | `"quarrydb v2\000"` written; `"BTree format 1\000"` still accepted |
| Version number (offset 96) | SQLite library version (e.g., 3049000) | Hardcoded `1` |
| Auto-vacuum field (offset 52) | Largest root B-tree page number | Always 0 |
| Incremental vacuum (offset 64) | 0 or 1 | Always 0 |
| Payload fractions (offsets 21-23) | Always 64, 32, 32 | Always 64, 32, 32 |
| KDF salt (offset 72) | Reserved expansion (zero) | 16-byte PBKDF2 salt when encrypted (`codec_kdf.go`); zero otherwise |

**Classification: Intentional** -- The magic string is intentionally different to
prevent SQLite from opening Go databases and vice versa. The auto-vacuum fields are
unused because auto-vacuum is not implemented. Go repurposes 16 of SQLite's reserved
header-expansion bytes (72-87) to store the PBKDF2 salt for KDF-derived codecs; it is
load-bearing (encryption detection in `db.go`, preserved across header rewrites in
`pager.go`), not vestigial. Bytes 88-91 stay reserved/zero.

### B-tree Page Header

Both implementations use the same page header format:

| Offset | Size | Description |
|--------|------|-------------|
| 0 | 1 | Page type (2, 5, 10, 13) |
| 1 | 2 | First free block offset |
| 3 | 2 | Cell count |
| 5 | 2 | Cell content area offset |
| 7 | 1 | Fragmented free bytes |
| 8 | 4 | Right-most child (interior only) |

**No drift** -- The B-tree page header format is identical.

---

## 6. Schema Format Version

### SQLite

SQLite defines 4 schema format versions:
1. Format 1: Original format
2. Format 2: Adds DESC indexes
3. Format 3: Adds boolean storage
4. Format 4: Default since SQLite 3.3.0 -- adds key-prefix compression, other optimizations

### Go

The Go implementation uses `SchemaFormat = 5` (set in `pager.go:initNewDB()`).

```go
p.header = dbHeader{
    SchemaFormat: 5,
    ...
}
```

Format 5 introduced the unified leaf cell overflow format where key+value are treated
as a single contiguous payload blob for overflow purposes. Older Go databases (format <5)
are rejected at open time:

```go
if p.header.SchemaFormat != 0 && p.header.SchemaFormat < 5 {
    return nil, ErrOldFormat
}
```

### Go Schema Format History

| Version | Description |
|---------|-------------|
| 1-3 | Never existed in Go implementation |
| 4 | Original Go format: `[varint(keyLen)] [key] [varint(valLen)] [value]` -- only values could overflow |
| 5 | Unified overflow: `[varint(keyLen)] [varint(valLen)] [key\|\|value]` -- both keys and values can overflow |

<a id="old-drift-schema-format-5-custom-not-sqlite-fmt4"></a>
### Drift

**Severity:** low

**Classification: Intentional** -- Go's "format 5" is NOT the same as SQLite's schema
format 4. It is a custom version number for the Go implementation's own format evolution.
The Go implementation never supported SQLite's schema formats 1-4. Format 5 specifically
signifies the two-varint leaf cell format with unified key/value overflow.

---

## 7. WAL (Write-Ahead Log)

### WAL Header (32 bytes)

| Offset | SQLite | Go |
|--------|--------|-----|
| 0-3 | Magic: `0x377f0682` (LE cksum) or `0x377f0683` (BE cksum) | Magic: `0x42540601` (always BE cksum) |
| 4-7 | Version: `3007000` | Version: `1000000` |
| 8-11 | Page size | Page size |
| 12-15 | Checkpoint sequence number | Checkpoint sequence number |
| 16-19 | Salt-1 | Salt-1 |
| 20-23 | Salt-2 | Salt-2 |
| 24-27 | Checksum-1 | Checksum-1 |
| 28-31 | Checksum-2 | Checksum-2 |

### WAL Frame Header (24 bytes)

Both use the same 24-byte frame header layout with identical field positions.

### WAL Checksum Algorithm

Both use the same paired-word recurrence:
```
s1 += x[i]   + s2;
s2 += x[i+1] + s1;
```

SQLite supports both little-endian and big-endian word interpretation (selected by
the WAL magic number's LSB). Go always uses big-endian (the magic `0x42540601`
has LSB=1, indicating big-endian checksums).

The Go implementation includes an unrolled 8x (4-pair) fast path using `unsafe`
pointer arithmetic (wal.go).

<a id="old-drift-pagemap-same-process-lookup"></a>
**Severity:** low (same-process lookup: in-process WAL lookup via Go map (O(1)) vs SQLite hash scan; cross-process still uses SHM)
<a id="old-drift-heap-shm-single-process-fallback"></a>
**Severity:** low (heap SHM fallback (single-process) on platforms without mmap SHM; SQLite always mmaps SHM)
### WAL Index (SHM)

Both implementations use the same SHM layout:
- Region 0: WAL index header (two copies of WalIndexHdr + WalCkptInfo) + hash tables
- Region N: Hash tables mapping page numbers to WAL frame positions
- Hash table: 4096 page-number entries + 8192-slot linear-probing hash (prime 383)

| Aspect | SQLite | Go |
|--------|--------|-----|
| SHM format | mmap'd file, native byte order | mmap'd file on `(linux \|\| darwin) && (amd64 \|\| arm64)`, heap on all other platforms (windows, wasm/js, the BSDs, non-amd64/arm64 arches) |
| Lock protocol | POSIX fcntl locks on SHM | Same for mmap; no-ops for heap mode |
| Same-process lookup | Iterates `aSegment[]` in `walIterator` | Uses in-process Go map (`pageMap`) |
| Cross-process lookup | Hash table scan (`walHashGet`) | `shmHashGet()` for cross-process, Go map for same-process |
| WalIndexHdr | 48 bytes, native byte order | 48 bytes, little-endian (matching x86 native) |
| WalCkptInfo | nBackfill + aReadMark[5] + aLock[8] + nBackfillAttempted | Same layout at same offsets |
| Reader slots | 5 (WAL_NREADER) | 5 (`aReadMark[5]`) |

### Checkpoint Modes

Both support: PASSIVE, FULL, RESTART, TRUNCATE with identical semantics.

<a id="old-drift-wal-magic-version-be-checksum"></a>
**Severity:** medium (distinct WAL magic/version + BE-only checksums; prevents cross-tool open, simplifies impl)
<a id="old-drift-wal-undo-via-pager-rollback"></a>
**Severity:** low (no sqlite3WalUndo; rollback resets wal.nFrame to savedWalFrame + rollbackToFrame trims pages)
### Drift Summary

| Aspect | Classification |
|--------|---------------|
| Different magic number | **Intentional** -- prevents cross-tool opening |
| Different version number | **Intentional** -- distinct format lineage |
| Big-endian only checksums | **Intentional** -- simplifies implementation |
| Go map for same-process reads | **Divergent** -- O(1) map vs hash table scan |
| Heap SHM fallback | **Divergent** -- enables non-mmap platforms |
| WAL undo (`sqlite3WalUndo`) | **Missing** -- Go uses pager-level rollback instead |
| First-opener `ftruncate(shm, 3)` marker | **Aligned (2026-07-10)** -- `newPlatformShm` now runs SQLite's full DMS first-attacher election (`unixLockSharedMemory`, os_unix.c:4860-4913, 3.52.0): F_GETLK probe → three-way branch (F_UNLCK: WRLCK + UNCONDITIONAL truncate-to-3 + atomic downgrade to RDLCK; F_RDLCK: join shared; F_WRLCK: back off BUSY, never join — the os_unix.c:4864-4871 race). The `Size()==0` gate is gone; a crash-persisted stale shm is physically reset by the first attacher and `recoverLocked` rebuilds from the WAL. See [§drift-2026-06-25-25](#drift-2026-06-25-25-first-opener-does-not-reset-a-stale-persisted-shm-trusts-checksum-vali) (RESOLVED) and item 2 below |
| Orphan-inode handling on open race | **Aligned** -- DB-file flock serializes last-client-unlink (see §SHM open/close protocol drift) |

### SHM open/close protocol drift (resolved 2026-04-21)

`shm_mmap.go:newPlatformShm` and `mmapShm.close` implement the POSIX
dead-man-switch (DMS) fcntl protocol for shm-file lifecycle. They used to
diverge from SQLite on three points; two are now aligned, one remains
intentional.

1. **Last-client-unlink serialization — now aligned with SQLite.** Previously
   we used a 50× inode-verify retry loop in `newPlatformShm` as a local
   substitute for SQLite's DB-file-lock invariant. We now adopt the SQLite
   approach: `pager.open` takes a shared `flock` on the DB file (held for
   the pager's lifetime); `pager.close` upgrades to exclusive to prove "last
   client" and passes that result to `shm.close(isLastClient)`. Any new
   opener blocks on shared DB-file acquisition while a closer holds
   exclusive — serializing shm unlink against new opens exactly as SQLite
   does in `wal.c:2487-2551` (`sqlite3WalClose`).

   See `internal/btree/dbfile_lock_unix.go` for the flock wrappers. The
   inode-verify retry loop in `newPlatformShm` is gone — a single-shot
   `osOpenFile` + `F_RDLCK(DMS)` now suffices.

   **Simplification vs. SQLite:** SQLite uses byte-range fcntl locks with a
   5-state protocol (NO/SHARED/RESERVED/PENDING/EXCLUSIVE) because it must
   also support rollback-journal mode. We only support WAL mode, so we use
   the 3-state subset we actually need (none / shared / exclusive) and BSD
   whole-file `flock` instead of fcntl byte-range locks — `flock` is
   per-file-description, dodging POSIX fcntl's "close any fd releases all
   inode locks" gotcha when multiple goroutines open the same DB path in a
   single process.

2. **`robust_ftruncate(hShm, 3)` marker — fully aligned 2026-07-10.**
   `newPlatformShm` runs the complete `unixLockSharedMemory` first-attacher
   election (`os_unix.c:4860-4913`, 3.52.0): an `F_GETLK` probe of the DMS
   byte, then a three-way branch — `F_UNLCK`: take the DMS EXCLUSIVE,
   truncate to 3 bytes UNCONDITIONALLY, atomically downgrade to SHARED;
   `F_RDLCK`: join shared (live peers maintain the shm); `F_WRLCK`: back off
   BUSY and re-probe, never join (C documents at `os_unix.c:4864-4871` that
   joining here re-opens the stale-shm window when the exclusive holder dies
   pre-truncate). The marker is smaller than `walIndexHdrSize` (48 bytes),
   and `region()`'s re-growth zero-fills, so `readHeader` can never validate
   crash-stale content and `recoverLocked` rebuilds from the WAL. The DMS
   SHARED lock is held for the attachment's lifetime; last-client unlink
   remains at the DB-file flock (item 1).

   *History:* first landed 2026-04-22 gated on `Size()==0` (fresh-create
   only); reopened 2026-06-25 because a crash-persisted stale shm has
   `Size()>0` and was adopted as-is; resolved 2026-07-10 by the election —
   see the first-opener stale-shm drift
   (#drift-2026-06-25-25-first-opener-does-not-reset-a-stale-persisted-shm-trusts-checksum-vali).

3. **Close ordering — aligned with SQLite.** Both implementations unlink
   before closing the shm fd (SQLite: `os_unix.c:5538-5541`; ours:
   `shm_mmap.go` `mmapShm.close`). With the DB-file lock now serializing
   at the outer layer (item 1), this is belt-and-suspenders rather than
   load-bearing.

---

## 8. Pager Layer

### SQLite Pager States

SQLite pager has 7 states:
```c
#define PAGER_OPEN                  0
#define PAGER_READER                1
#define PAGER_WRITER_LOCKED         2
#define PAGER_WRITER_CACHEMOD       3
#define PAGER_WRITER_DBMOD          4
#define PAGER_WRITER_FINISHED       5
#define PAGER_ERROR                 6
```

### Go Pager States

```go
const (
    pagerOpen   pagerState = iota  // 0
    pagerReader                     // 1
    pagerWriter                     // 2
    pagerError                      // 3
)
```

<a id="old-drift-pager-state-machine-simplified"></a>
**Severity:** low (WAL-only 4-state pager vs SQLite 7-state; no rollback journal / on-disk subjournal)
### Feature Comparison

| Feature | SQLite | Go |
|---------|--------|-----|
| Pager states | 7 (granular writer sub-states) | 4 (simplified) |
| Journal modes | DELETE, TRUNCATE, PERSIST, MEMORY, WAL, OFF | WAL only |
| Rollback journal | Full implementation | Not implemented |
| Lock escalation | SHARED -> RESERVED -> PENDING -> EXCLUSIVE | WAL write lock only |
| Multi-process support | Full (via file locks + SHM) | mmap-backed SHM on `(linux \|\| darwin) && (amd64 \|\| arm64)`; heap fallback (single-process) elsewhere |
| Hot journal rollback | Automatic recovery | Not applicable (no rollback journal) |
| Sub-journal (savepoint journal) | Written to disk | In-memory page copies |
| NOCONTENT optimization | `PAGER_GET_NOCONTENT` flag | `getPageNoContent()` |
| DONT_WRITE flag | `PGHDR_DONT_WRITE` in page flags (no effect in WAL mode: only `pager_write_pagelist` reads it) | None — frames are written at spill and commit |
| Page size changes | `sqlite3BtreeSetPageSize()` | Fixed at open time |
| Deferred durability | `PRAGMA synchronous=NORMAL` | `NoCommitSync` option |
| In-memory databases | `:memory:` or `PRAGMA journal_mode=MEMORY` | `InMemory` option with `memFrames` WAL |
| Write-transaction page map | Pages in cache with `PGHDR_DIRTY` | Writer uses `writerCache` dirty list — matches SQLite |

**Classification: Structural** -- The Go pager is WAL-only and significantly simpler.
The main missing features are: rollback journal (DELETE/TRUNCATE/PERSIST modes),
fine-grained writer state machine (4 writer sub-states collapsed to 1), and on-disk
sub-journaling for savepoints.

---

## 9. Page Cache and Memory Management

### SQLite (pcache.c / pcache1.c)

- Two-layer design: generic `pcache.c` interface + pluggable `pcache1.c` default
- LRU eviction with configurable maximum cache size
- Reference counting with pinning
- `purgeable` flag to disable eviction
- Global slab allocator (`pcache1_g`) pre-allocates page buffers at init time
  (`sqlite3PCacheBufferSetup`, `pcache1.c:271-291`)
- Per-cache bulk allocation (`pFree` list, `pcache1InitBulk`, `pcache1.c:297-330`)
- `underPressure` flag when slab free list drops below reserve (`pcache1.c:350,389`)
- Admission control via `createFlag` (0=lookup, 1=soft, 2=hard; `pcache1.c:881-892`)
- `nRecyclable` count of unpinned clean pages in LRU (`pcache1.c:197`)
- Immediate eviction on unpin when overfull (`pcache1Unpin`, `pcache1.c:1094-1095`)
- LRU insert at HEAD (MRU), evict from TAIL (LRU) (`pcache1.c:1098-1101`, `623-624`)
- Dirty page move-to-front on unpin (`pcache.c:558`, `PCACHE_DIRTYLIST_FRONT`)
- Persistent cache across transactions (`pagerBeginReadTransaction`, `pager.c:3246-3267`)
- `PGHDR_DONT_WRITE`, `PGHDR_NEED_SYNC`, `PGHDR_MMAP`, `PGHDR_WAL_APPEND` flags
- Supports shared cache mode (multiple connections sharing one BtShared)

### Go (pcache.go, page_slab.go, db.go)

- Single-layer design, no mutex (each cache is single-goroutine owned)
- Per-connection caches: writer has `writerCache`, each reader gets a private
  cache from `sync.Pool` (`readerCachePool`)
- **Global slab allocator** (`page_slab.go`): process-global `pageSlab` singleton
  allocates one buffer and carves it into page slices. `Get()` pops from the free
  list, falls back to the `sync.Pool`, then `make()` (overflow). `Put()` returns
  slab buffers to the free list and overflow buffers to the `sync.Pool`.
  `UnderPressure()` atomic flag when the free list drops below `nReserve`
  (10% + 1 of slab size)
- **Per-cache bulk allocation** (`pcache.initBulk`): first `create()` call
  pre-allocates up to 20 page structs with data buffers from the heap
- **LRU**: insert at HEAD (`lruPrepend`), evict from TAIL (`evictOne`). Correct
  LRU semantics — most recently released at head, least recently used at tail
- **Dirty list move-to-front**: `dirtyMoveToFront()` on unpin ensures recently
  released dirty pages are preserved while stale ones are spilled
- **Admission control**: `create(pgno, createFlag)` — soft creates (readers,
  `createFlag=1`) return nil when 90% of cache is pinned or when slab is under
  pressure with low recyclable ratio. Hard creates (writers, `createFlag=2`)
  always proceed
- **`nRecyclable`**: count of unpinned clean pages in LRU, incremented in
  `lruPrepend`, decremented in `lruRemove`/`evictOne`
- **Immediate eviction on unpin**: when cache is overfull (`nPage > maxPages`),
  clean pages are discarded on `release()` instead of entering LRU. Matches
  SQLite `pcache1Unpin` (`pcache1.c:1094`): `pGroup->nPurgeable > pGroup->nMaxPage`
- **Page-cache hash**: pages are found via a chained hash table (`apHash []*page`
  + `page.hashNext`), a direct port of SQLite's `PCache1.apHash` (`pcache1.c:200`).
  Membership is carried on the page (`page.inCache`), so `release()` gates the LRU
  insert on a field read rather than a second hash probe (drift #2 resolved; see
  below)
- **Buffer lifecycle**: `clear()`, `discard()`, `truncate()` return data buffers
  to the global slab. `pFree` buffers also returned to slab on `clear()`
- **Persistent reader cache**: reader caches are returned to `readerCachePool`
  on `Rollback()` with pages intact. On next `BeginRead()`, cache is cleared
  only if `dataVersion` or `walMaxFrame` changed (dual-check to avoid ABA from
  checkpoint restart and TOCTOU race)
- **Max concurrent readers**: `readerSem` channel with capacity `MaxReaders`
  (default 4) limits concurrent read transactions per DB. Bounds memory from
  persistent reader caches. `closeCh` unblocks waiters on DB close
- Pin counting (similar to SQLite's reference counting)
- `purgeable` flag matching SQLite's `pcache1.bPurgeable`
- `page.cache` backpointer for routing releases to the correct cache
- `ConfigPageCache(pageSize, nPages)` public API to pre-initialize the global
  slab (mirrors `sqlite3_config(SQLITE_CONFIG_PAGECACHE)`)

### Memory Bound

Per-DB reader cache memory: `MaxReaders × readerCacheSize × pageSize`.
Example: 4 readers × 50 pages × 4096 bytes = 800KB per DB.
With 200 open DBs: 200 × 800KB = ~156MB reader cache total.
Writer caches (1 per DB): bounded by `CacheSize × pageSize` per DB, with buffers
drawn from the global slab that enforces a process-wide soft cap.

<a id="old-drift-pcache-dirty-list-unsorted-wal-write"></a>
**Severity:** low (dirty list written to WAL unsorted (MRU->LRU); SQLite pgno-sorts. Harmless: WAL frames are pgno-addressed -- see "Dirty-list order" row)
### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| Architecture | Two-layer (pluggable `pcache2` interface) | Single-layer (no vtable, drift #6) |
| Page struct | Two structs: `PgHdr` (generic) + `PgHdr1` (pcache1-specific) | Single `page` struct (drift #5) |
| Spill victim search | `pSynced` + `pDirtyTail` two-pass (prefers non-`NEED_SYNC`) | `dirtyTail` single-pass; no `pSynced` in WAL-only (drift #19) |
| Dirty-list order | `sqlite3PcacheDirtyList` returns pgno-sorted (`pcache.c:783-818`) | `dirtyPages` walks MRU→LRU, unsorted; WAL frames written in that order (no correctness impact — frames are pgno-addressed; page-1-first holds incidentally since page 1 is dirtied last) |
| Slab allocator | Contiguous `void*` buffer, pointer arithmetic (`pcache1.c:283-288`) | One contiguous `[]byte` carved into page-capped three-index slices; the free list is a `[][]byte` stack rather than a list threaded through the slots |
| Slab buffer return | Range check `SQLITE_WITHIN` (`pcache1.c:381`) | Range check against the slab's backing array (`pageSlab.within`); overflow buffers recycle via `sync.Pool` where SQLite frees them; a slab buffer arriving at a full list is dropped where C asserts |
| Slab init | Library init `pcache1Init` (`pcache1.c:695-741`) | Explicit `ConfigPageCache()` before `Open`; `Open` with `UsePageSlab` fails with `ErrPageSlabNotInitialized` otherwise (drift #9) |
| Bulk alloc | Contiguous `pBulk` carved into slots (`pcache1.c:312-327`) | Individual page structs with slab buffers (drift #10) |
| Page flags | Bitmask on each page | None (`hasContent` mirrors `BtShared.pHasContent`, not a page flag) |
| Cache ownership | Per-connection (private) | Per-connection (private) — matches SQLite |
| Thread safety | Per-connection (no mutex needed) | Per-connection (no mutex needed) — matches SQLite |
| PGroup cross-cache stealing | Enabled in single-thread mode (`pcache1.c:718-719`) | No PGroup; each cache isolated (drift #1) |
| Hash table | `apHash[]` with chaining (`pcache1.c:199-200`) | `apHash []*page` with chaining via `page.hashNext` — matches SQLite (drift #2 resolved 2026-05-22; see "Page-Cache Hash Table" below) |
| LRU structure | Circular list with anchor node (`pcache1.c:112-115`) | Doubly-linked list with head/tail pointers (drift #3) |
| `createFlag=0` | Lookup only, no create | Dropped; `fetch()` handles lookup-only (drift #13) |
| Max page check | PGroup-level (`pcache1.c:1094`) | Per-cache + global slab pressure (drift #14) |
| Persistent cache staleness | File change counter read from DB file (`pager.c:5410-5418`) | `dataVersion` counter + `walMaxFrame` dual check (drift #11) |
| Max concurrent readers | N/A | `readerSem` channel (Go-specific addition) |
| pcache struct recycling | `malloc`/`free` | `sync.Pool` (drift #12) |

**Classification: Structural** -- The Go pcache now closely mirrors SQLite's pcache1.c
memory management model (slab allocator, bulk alloc, LRU ordering, admission control,
buffer recycling) while keeping Go-idiomatic data structures. The persistent reader
cache and max-readers limiter are additions for the many-open-databases scenario.

---

## 10. Freelist Management

### SQLite

SQLite uses a trunk/leaf freelist format (btree.c):
- Trunk page: `[4B next_trunk] [4B leaf_count] [4B leaf_pgno * N]`
- Max leaves per trunk: fills to `usableSize/4 - 8` (`freePage2`, btree.c:6913), reserving 6 slots for pre-3.6.0 backward compat; the *corruption ceiling* is `usableSize/4 - 2`
- Pages freed via `freePage2()` which handles auto-vacuum pointer-map updates
- `btreeSetHasContent()` / `btreeGetHasContent()` with `BtShared.pHasContent` bitvec
- `PGHDR_DONT_WRITE` flag on freed leaf pages

### Go

The Go implementation uses the same trunk/leaf format (pager.go):
- Same layout: `[4B next_trunk] [4B leaf_count] [4B leaf_pgno * N]`
- Fills trunks to `(usableSize - 8) / 4` == `usableSize/4 - 2` (SQLite's corruption ceiling), **not** SQLite's conservative `usableSize/4 - 8` — see Drift
- `hasContent` map (replacing SQLite's bitvec) for savepoint-safe freelist reuse
- No `PGHDR_DONT_WRITE` equivalent: in WAL mode the flag has no effect (only the rollback-journal writer reads it; frames are written at spill and commit)
- Bounds validation on trunk/leaf page numbers

<a id="old-drift-freelist-trunk-fill-corruption-ceiling"></a>
**Severity:** medium (trunk fills to usableSize/4-2 (corruption ceiling) not SQLite's conservative -8; pre-3.6.0 readers flag it corrupt)
### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| Freelist format | Trunk/leaf linked list | Identical trunk/leaf linked list |
| hasContent tracking | Bitvec (`pHasContent`) | Go map (`hasContent`) |
| dontWrite flag | Page header flag (`PGHDR_DONT_WRITE`), no I/O effect in WAL mode | None |
| Auto-vacuum integration | Pointer-map page updates during free/alloc | Not applicable |
| Leaf-first allocation | Prefers leaf pages from most-recent trunk | Same behavior |
| Trunk fill bound | Fills to `usableSize/4 - 8` (6 slots reserved for pre-3.6.0 compat) | Fills to `usableSize/4 - 2` (the corruption ceiling) — 6 more leaves/trunk; format drift vs SQLite <3.6.0 only (3.6.0+ accepts it) |

**Classification: Intentional (format) / Divergent (trunk fill)** -- The format is identical
and implementation details differ harmlessly (map vs bitvec). One behavioral drift: quarrydb
packs freelist trunks to the corruption ceiling (`usableSize/4 - 2`) rather than SQLite's
conservative `usableSize/4 - 8`, so trunks it writes carry up to 6 more leaves than SQLite
would — readable by SQLite 3.6.0+ but flagged corrupt by pre-3.6.0. The auto-vacuum
pointer-map integration is absent because auto-vacuum is not implemented.

---

## 11. Overflow Chain Read/Write

### SQLite (`accessPayload()` in btree.c:5121)

- Reads overflow chains via cursor-attached `aOverflow[]` cache
- Supports both read and write operations (`eOp` parameter)
- Can skip directly to a specific overflow page using the cached page numbers
- Supports `SQLITE_DIRECT_OVERFLOW_READ` optimization (bypass page cache for reads)
- Offset-based partial reads supported natively

### Go (pager.go)

Three functions:
- `writeOverflowChain()`: Allocates pages, writes data sequentially
- `readOverflowChainAt()`: Reads via writer cache (`getPageWriter`) -- for writers
- `readOverflowChainReader()`: Reads via reader's private cache (`getPageReader`) -- for readers

Key features:
- **Per-connection cache isolation**: Readers use their own private cache for overflow
  reads, matching SQLite's per-connection model
- **Circular chain protection**: `maxIter` counter prevents infinite loops on
  corrupt circular overflow chains
- **Bounds checking**: Overflow page numbers validated against `dbSize`
- No overflow page number cache (unlike SQLite's `aOverflow[]`)
- Offset-based partial reads supported via `readOverflowAt` (skips whole pre-offset
  pages by following only the next-pointer); the chain readers
  `readOverflowChainAt`/`readOverflowChainReader` read from the start

<a id="old-drift-no-aoverflow-page-cache"></a>
**Severity:** low (no aOverflow[] cursor cache; overflow chains re-walked from start each read (perf, not correctness))
### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| Overflow page cache | `aOverflow[]` on cursor | None |
| Partial reads | Offset-based reads supported | Offset reads via `readOverflowAt`; chain readers (`readOverflowChainAt/Reader`) read from start |
| Cache isolation | Per-connection caches | Per-connection caches — matches SQLite |
| Direct overflow read | Bypass page cache for large reads | Not implemented |
| Circular chain protection | Trusts page structure | `maxIter` counter + bounds checking |
| Write support | `eOp=1` writes through overflow chain | Separate `writeOverflowChain()` |

**Classification: Divergent** -- The Go implementation matches SQLite's per-connection
cache model for overflow reads. It lacks the overflow page cache (`aOverflow[]`), which
means repeated reads of the same overflow cell are more expensive.

---

## 12. MVCC / Snapshot Isolation

### SQLite

WAL mode provides snapshot isolation:
1. Reader records `mxFrame` at transaction start
2. `sqlite3WalFindFrame()` only returns frames <= `mxFrame`
3. Pages not in WAL (within snapshot) are read from the database file
4. Writer appends new frames beyond `mxFrame`; readers don't see them
5. Checkpoint copies frames to database file; old readers continue seeing old data

SQLite relies on the WAL frame lookup being bounded by `mxFrame`. The page cache
holds "current" versions, and WAL provides the historical view.

### Go

The Go implementation uses per-connection page caches matching SQLite's model:

1. **`walMaxFrame` per transaction**: Each read transaction records its snapshot point
2. **Per-connection reader caches**: Each reader gets a private `pcache` from a pool,
   pages are cached across lookups within the transaction and recycled on rollback
3. **`getPageReader()`**: Checks reader cache, validates against WAL index, reads from
   WAL/disk/masterStore on miss, populates cache for subsequent accesses
4. **Writer cache**: Writer uses `writerCache.fetch()` directly to see its own dirty
   pages — same as SQLite's per-connection PCache approach
5. **Cache staleness check**: When a cached page has been updated beyond the reader's
   snapshot (`latestFrame > walMaxFrame`), the reader evicts the stale entry and
   re-reads from WAL/disk

### Invariant

Readers use their private cache via `getPageReader()`. Overflow pages use
`readOverflowChainReader()`. The writer uses `writerCache` via `getPageWriter()`.
Each goroutine accesses only its own cache — no mutex needed.

---

## 13. Corruption Protection

### SQLite

SQLite uses extensive bounds checking throughout cell parsing:
- `SQLITE_CORRUPT_PAGE(pPage)` and `SQLITE_CORRUPT_BKPT` macros
- Cell size validated against page boundaries
- Key size validated: `nCell/pCur->pBt->usableSize > pCur->pBt->nPage` check
- `BT_MAX_LOCAL` constant: `65501` (65536 - 35) as absolute maximum
- `BTCURSOR_MAX_DEPTH`: 20 levels maximum tree depth
- `sqlite3FaultSim()` for testing error paths

### Go

The Go implementation has:
- `maxPayloadAlloc = 1 << 30` (1 GB) as a safety cap on varint-decoded sizes
- `ErrCorrupt` returned on all bounds violations
- `maxKeySize = 1 << 30` (1 GB) limit on key sizes
- `btCursorMaxDepth` for tree depth limiting (matching SQLite)
- Varint safety: `getVarintSafe()` checks buffer bounds
- Overflow chain: `maxIter` counter and page number bounds checking
- Freelist: leaf count and page number validation

### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| Max local payload | `BT_MAX_LOCAL = 65501` | `maxLocalPayload()` computed from usableSize |
| Max total payload | Validated against `nPage * usableSize` | `maxPayloadAlloc = 1 << 30` |
| Approach | Per-access bounds checking with macros | Per-access bounds checking with error returns |
| Overflow protection | Trust chain structure | `maxIter` + bounds checks |
| Max tree depth | `BTCURSOR_MAX_DEPTH = 20` | `btCursorMaxDepth` (same value) |

<a id="old-drift-corruption-fixed-1gb-payload-cap-vs-npage-validation"></a>
**Severity:** low

**Classification: Divergent** -- Both implementations protect against corruption, but
the specific cap values differ. SQLite's `nCell/usableSize > nPage` check is more
precise (validates against actual database size), while Go uses a fixed 1 GB cap.

<a id="old-drift-additive-maxiter-circular-chain-guard"></a>
**Severity:** low

The Go implementation adds circular-chain protection that SQLite doesn't need
(SQLite trusts the page structure more due to its integrity check infrastructure).

---

## 14. Integrity Check

### SQLite (`sqlite3BtreeIntegrityCheck()` in btree.c:11126)

Checks:
- Page reference bitmap (every page referenced exactly once)
- Freelist structure (trunk/leaf counts match header)
- Specific B-tree root pages (passed as `aRoot[]` array)
- Cell pointer bounds and overlap (using min-heap)
- Key ordering within pages
- Uniform depth of children in interior pages
- Overflow chain length matches expected count
- Fragmentation byte count accuracy
- Auto-vacuum pointer-map consistency
- `PENDING_BYTE` page exclusion
- Can do partial checks (subset of root pages)

### Go (`IntegrityCheck()` in integrity.go)

Checks:
- Page reference bitmap (same approach)
- Freelist structure validation
- B-tree page types (only `pageTypeLeafIdx` and `pageTypeIntIdx`)
- Cell pointer bounds and overlap (min-heap, same algorithm)
- Key ordering (including full overflow key reads)
- Cross-boundary divider key ranges: every key threaded against `[lower, upper)` bounds
  down the recursion (`keyInBounds`, commit 97e9236) — the quarrydb analogue of SQLite's
  `piMinKey`/`maxKey` machinery (btree.c:10953-11029), transposed to the smallest-key-of-
  right-subtree `<,>=` divider invariant
- Uniform child depth
- Overflow chain page count
- Fragmentation byte count
- Orphan page detection
- Master table structure (page 1 -> namespace root pages)
- Database size capping against file/WAL size

### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| Multi-tree support | Checks specific root pages from `aRoot[]` | Discovers trees from master table on page 1 |
| Auto-vacuum checks | Pointer-map consistency | Not applicable |
| PENDING_BYTE page | Excluded from reference check | Not applicable |
| Partial checks | Supported via `aRoot[0]==0` | Not supported |
| Cell counts | Written to `aCnt[]` output | Not tracked |
| Heap for coverage | Uses page-sized malloc (`sqlite3PageMalloc`) | Uses dynamic `[]uint32` slice |
| Error output | String accumulator (`StrAccum`) | `[]string` slice |

**Classification: Divergent** -- Both perform the same core checks (page reference
bitmap, freelist, cell bounds, key ordering, overflow chains, fragmentation). The Go
version auto-discovers B-tree roots from the master table rather than taking them as
input. Auto-vacuum and PENDING_BYTE checks are absent because those features don't exist.

**Codec integrity sweep (`integrity_sweep.go`).** Separate from the structural
`IntegrityCheck` above, quarrydb adds `VerifyIntegrity` — a per-page codec/AEAD sweep
(`verifyCksumPage` / `verifyAEADPage`) that re-hashes (cksum codec) or AEAD-decrypts every
page to detect ciphertext tampering or bit-rot. No SQLite analogue: stock SQLite has no
page-level MAC, and this is the codec layer's own consistency check. quarrydb-specific.

<a id="old-drift-checklist-unconditional-size-mismatch-report"></a>
**Resolved (stale, 2026-06-25)** — Go now implements the `nErrAtStart==len(ic.errors)` suppression guard at integrity.go:108,168,172; the cited C line is stale (guard is now btree.c:10763, with nErrAtStart captured at btree.c:10713).
**Severity:** low
and it emits the size/overflow count-mismatch message
unconditionally, lacking SQLite's `nErrAtStart==pCheck->nErr` suppression (btree.c:10781),
so it can pile a redundant line onto an already-reported corruption.

---

## 15. Cursor Implementation

### SQLite (`BtCursor` in btreeInt.h:531)

```c
struct BtCursor {
    u8 eState;              // VALID, INVALID, SKIPNEXT, REQUIRESEEK, FAULT
    u8 curFlags;            // BTCF_WriteFlag, BTCF_ValidNKey, BTCF_ValidOvfl, etc.
    Pgno *aOverflow;        // Cache of overflow page locations
    void *pKey;             // Saved key for REQUIRESEEK restoration
    i64 nKey;               // Key size or integer key
    i8 iPage;               // Current depth in page stack
    u16 ix;                 // Current cell index on current page
    u16 aiIdx[19];          // Cell indices for parent pages
    MemPage *pPage;         // Current leaf page
    MemPage *apPage[19];    // Parent page stack
    CellInfo info;          // Parsed cell info cache
};
```

Key features:
- **5 cursor states** with automatic save/restore (`REQUIRESEEK`)
- **Overflow page cache** (`aOverflow[]`)
- **Cell info caching** (`info` field parsed lazily)
- **Max depth 20** (stack-allocated arrays)
- **Skip-next** optimization for delete-during-iterate
- **Write cursors** can modify the tree while iterating

### Go (`Cursor` in btree.go)

```go
type Cursor struct {
    bt         *btree
    stack      []cursorFrame
    state      cursorState // invalid, valid, skipNext, requireSeek, fault
    skipNext   int8        // side of the saved key a restored cursor landed on
    savedKey   []byte      // the key a saved cursor seeks again
    nextCursor *Cursor     // the writer's cursor list (pager.cursors)
}
type cursorFrame struct {
    pgno    uint32
    cellIdx int
    pg      *page  // pinned page (non-nil only for leaf)
}
```

Key features:
- **5 states** (`cursorState`): invalid, valid, skipNext, requireSeek, fault
- **Save/restore**: a write transaction's cursors are linked on `pager.cursors`
  (`BtShared.pCursor`, btree.c:4741). `btree.Put` / `btree.Delete` call
  `pager.saveAllCursors(root)` before a page of the tree changes
  (`sqlite3BtreeInsert` btree.c:9424, `sqlite3BtreeDelete` btree.c:9917), and copy
  the caller's key and value when a cursor let a page go — they may be slices of
  it (SQLite's writing cursor keeps its pages, `pExcept`, and its payload is the
  VDBE's own). `WriteTx.RollbackToSavepoint` saves every root before the pager
  plays the savepoint back (`sqlite3BtreeSavepoint` btree.c:4614); `DeleteNamespace`
  trips the dropped root's cursors (`sqlite3BtreeTripAllCursors` btree.c:4467),
  and the rollback of a savepoint opened before the drop revives them, while it
  ends the cursors on a tree created inside it (`pager.schemaRolledBack`; the VDBE
  trips every cursor on the rollback of a savepoint that changed the schema,
  vdbe.c OP_Savepoint). A saved cursor copies its key and releases its pages
  (`saveCursorPosition` btree.c:756); its next move or read seeks the key again
  (`btreeRestoreCursorPosition` btree.c:896). The key gone, the cursor stands on a
  neighbour in `cursorSkipNext`, and the move onward in the direction it landed —
  `Next` after the key, `Previous` before it — yields the neighbour without
  stepping (`btreeNext` btree.c:6315); a read of it reports `ErrKeyNotFound` (the
  VDBE's nullRow, vdbeaux.c:3830). A move that fails ends the cursor
  (`cursorFault`), as does the end of a write transaction in the pager's error
  state.
- **Dynamic stack** (slice, not fixed-size array)
- **Only leaf page pinned** (interior pages released during descent)
- **Read-only** (no write cursor support; writes descend on their own)
- **SeekNear optimization**: checks if target key is within current leaf bounds
- **No overflow page cache**
- **No cell info caching**

### Drift

| Aspect | SQLite | Go |
|--------|--------|-----|
| States | 5 (VALID, INVALID, SKIPNEXT, REQUIRESEEK, FAULT) | 5 (the same) |
| Page stack | Fixed-size arrays (20 depth) | Dynamic slice |
| Pinned pages | All pages in stack pinned | Only leaf page pinned |
| Overflow cache | `aOverflow[]` | None |
| Cell info cache | `CellInfo info` | None |
| Write support | Full (BTCF_WriteFlag) | Read-only |
| Save/restore | Automatic via `pKey`/`nKey` | Same: `savedKey`, `saveAllCursors` at Put / Delete / savepoint rollback |
| Delete during iterate | `SKIPNEXT` mechanism | Same (`cursorSkipNext`) |
| Cursor list | `BtShared.pCursor`, every cursor | `pager.cursors`, the writer's cursors only: a reader's cursor reads a snapshot no write touches |
| Trip on tx rollback | `sqlite3BtreeTripAllCursors` | The layer above closes a transaction's iterators before the btree tx ends (tx.go tripIters); the list is reset with the write; a write ending in the pager's error state trips them |
| Writer's payload | The VDBE's own; `pExcept` keeps the writing cursor's pages | Put / Delete copy key and value when a cursor let a page go |
