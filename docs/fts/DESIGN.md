# Full-Text Search (FTS) in quarrydb — Design

Status: **draft / in progress** (branch `btree-fts`).

This document describes the lexical full-text-search layer being added to
quarrydb. It captures the architecture, the on-disk format, and — importantly —
the decisions that are **expensive to reverse** so we get them right on the
first pass.

## Goals & constraints

quarrydb is an embedded, single-process, pure-Go document store (the storage
engine is a custom B-tree, a Go port of SQLite's pager/wal/btree). FTS must fit
that substrate, not fight it.

- **Scale**: local-first / personal. 10k–1M documents, tens to low-hundreds of
  MB of text per device. Not billions of docs.
- **Latency**: interactive, sub-100ms for typical multi-term queries.
- **Updates**: real-time, incremental. Documents change constantly as the user
  edits. No batch rebuilds, no background segment merges.
- **Queries**: ranked bag-of-words (BM25) is the priority; prefix /
  search-as-you-type is important; phrase queries matter (and are load-bearing
  for CJK, see below). Fuzzy/typo tolerance is a later nice-to-have.
- **Multilingual**: Latin, Cyrillic, CJK, etc. Tokenization must "just work"
  without per-field language configuration.
- **Pure Go, no CGO, single binary.** The index lives inside the B-tree pages so
  it automatically inherits the WAL, atomic commit, at-rest encryption, and
  per-page checksums. No separate index file with its own durability story.

## Core decision: the B-tree *is* the inverted index

Classic FTS engines (Lucene/Tantivy, and SQLite's own FTS5) use LSM-style
immutable segments with background merges. That design exists to tame random
B-tree writes on multi-GB corpora — a problem we **do not have** at local-first
scale (the working set fits in the page cache). Building a segment/merge engine
inside our B-tree would pollute the single-writer transaction model for no
benefit.

Instead we lean into the B-tree: FTS is just a set of ordinary B-tree
namespaces, maintained synchronously inside the same write transaction as the
document it indexes. This mirrors exactly how quarrydb's existing range indexes
work (`ix:<coll>:<field>` namespaces, key-encode → `Put` in the write tx).

## Namespaces

Following the existing `ix:` / `vix:` conventions, FTS adds (per indexed
collection+index) these namespaces under an `fts:` prefix:

| Namespace      | Key                              | Value                                   | Role |
|----------------|----------------------------------|-----------------------------------------|------|
| `fts:docmap`   | `StringDocID` / `IntDocID`       | the other direction                     | map user UUID ⇄ internal int id |
| `fts:meta`     | small fixed keys                 | counters                                | `N` (doc count), total tokens (→ avgdl), IntDocID sequence |
| `fts:vocab`    | `term`                           | `varint(docFreq)`                       | BM25 `df`; CBO selectivity; prefix dictionary |
| `fts:docinfo`  | `IntDocID`                       | `varint(docLenInTokens)`                | BM25 doc-length normalization |
| `fts:postings` | `Tuple(term, IntDocID/128)`      | packed delta-varint blob                | the inverted index (bounded chunks) |

`fts:docterms` (`IntDocID` → analyzed terms) is optional — see "Updates".

### The internal integer doc id (`IntDocID`)

Documents have string/UUID primary keys. Posting compression relies entirely on
delta-encoding **monotonically increasing integers**, so postings never use the
string id. `fts:docmap` allocates a fresh sequential `IntDocID` per inserted
document from a counter in `fts:meta`.

> **Hard invariant:** `IntDocID` is strictly increasing and **never reused**,
> even after a document is deleted. The delta-encoding inside a chunk assumes
> ascending ids; reusing an id can place a smaller id after a larger one and
> corrupt the delta chain. Deleted ids simply leave holes (harmless — a varint
> gap of 5 costs the same as a gap of 1).

## Postings layout: bounded chunks

Two obvious layouts are both traps:

- **one key per `(term, docId)`** — no read-modify-write, but B-tree per-cell
  framing on every word occurrence bloats the file 5–10×.
- **one key per `term` with a monolithic posting blob** — appending one doc to a
  frequent term ("the") is a read-modify-write of a 100KB+ value that spills to
  overflow pages: catastrophic write amplification.

We use **bounded chunks**: group a term's postings into fixed blocks of
`CHUNK = 128` documents.

```
key   = anyenc.Tuple(term, IntDocID / 128)
value = [ version, <per-doc records...> ]
        per-doc record = DocIdDelta(varint), TF(varint), PosDelta1(varint), ...
```

