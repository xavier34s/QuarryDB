# QuarryDB

[![Go Reference](https://pkg.go.dev/badge/github.com/xavier34s/QuarryDB/v2.svg)](https://pkg.go.dev/github.com/xavier34s/QuarryDB/v2)
[![Go Report Card](https://goreportcard.com/badge/github.com/xavier34s/QuarryDB/v2)](https://goreportcard.com/report/github.com/xavier34s/QuarryDB/v2)
[![MIT License](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE.md)

A **document-oriented embedded database** for Go with a MongoDB-like query language, built on an in-tree btree/pager/WAL storage engine derived from SQLite (aligned with its design, not a literal port — the on-disk format is our own).
Schema-less documents, rich indexes, full-text and vector search, ACID transactions, multi-process access, page-level integrity and optional encryption — pure Go, no CGO.

## Features

* **Mongo-style queries** — `$eq/$in/$gt/...`, logical operators, dot-path fields, modifiers (`$set`, `$inc`, ...). Formal semantics in [docs/query-filter-contract.md](docs/query-filter-contract.md).
* **Indexes** — compound, unique, sparse, multikey (arrays), asc/desc per field; created and dropped at runtime.
* **Cost-based planner** — index selection driven by btree page statistics and per-prefix selectivity sketches; `Explain()` shows the chosen plan and its candidates.
* **Full-text search** — btree-resident inverted index with BM25 ranking via `$text`: phrases, prefixes, anchored and per-field matching for search-as-you-type. See [docs/full-text-search.md](docs/full-text-search.md).
* **Vector search** — btree-resident ANN indexes (IVF-SQ, HNSW, brute-force) via `$knn`. See [docs/vector-search.md](docs/vector-search.md) and [docs/vector-engine.md](docs/vector-engine.md).
* **Aggregation** — MongoDB-style pipelines: shaping (`$match`, `$group`, `$sort`, `$unwind`, `$facet`, ...), computed expressions (arithmetic, conditionals, comparisons, date math), field-to-field `$expr` predicates, primary-key `$lookup` joins, and materialization via `$merge`/`$out` — with planner pushdown. See [docs/aggregation.md](docs/aggregation.md).
* **ACID transactions** — snapshot-isolated read transactions, single-writer write transactions.
* **Multi-process** — SQLite-like contract: any number of OS processes may open, read and write the same database file at any time (WAL + shared-memory index, busy handling, cross-process DDL reconciliation).
* **Durability** — idle auto-flush, explicit checkpointing, crash-safe WAL recovery, sentinel-triggered quick check after unclean shutdown.
* **Integrity & encryption** — per-page XXH3-128 checksums by default; optional AES-GCM or (X)ChaCha20-Poly1305 (AEAD doubles as integrity).
* **Streaming iterators** — low-memory scans with a cursor API; [AnyEnc](anyenc) arena encoding minimizes GC churn.
* **Cross-platform** — pure Go, no CGO; runs anywhere Go runs, including `js/wasm` (see [wasm/](wasm)).
* **CLI** — inspection, import/export and interactive shell.

## Quick start

### Install

```bash
go get github.com/xavier34s/QuarryDB/v2
```

CLI (optional):

```bash
go install github.com/xavier34s/QuarryDB/cmd/quarrydb-cli2/v2@latest
```

### Hello, QuarryDB

```go
package main

import (
    "context"
    "fmt"
    "log"

    quarrydb "github.com/xavier34s/QuarryDB/v2"
    "github.com/xavier34s/QuarryDB/v2/anyenc"
)

func main() {
    ctx := context.Background()

    db, err := quarrydb.Open(ctx, "/tmp/demo.db", nil)
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    users, _ := db.Collection(ctx, "users")

    _ = users.Insert(ctx,
        anyenc.MustParseJson(`{"id": 1, "name": "John"}`),
        anyenc.MustParseJson(`{"id": 2, "name": "Jane"}`),
    )

    res, _ := users.Find(`{"id": {"$in": [1,2]}}`).Sort("-name").Iter(ctx)
    for res.Next() {
        doc, _ := res.Doc()
        fmt.Println(doc.Value().String())
    }

    // Storage footprint: doc count, sizes, compression and per-index stats.
    st, _ := users.Stats(ctx)
    fmt.Printf("docs=%d total=%d bytes ratio=%.2fx\n",
        st.DocCount, st.TotalSizeBytes, st.CompressionRatio)
}
```

The full end-to-end example lives in [`example/`](example) and the [API docs](https://pkg.go.dev/github.com/xavier34s/QuarryDB/v2).

> **Choosing document ids.** Unlike SQLite there is no hidden rowid — the document id is the btree key. Increment-like ids (`anyenc.NewObjectID()`, timestamps, sequences) keep inserts append-ordered and reads cache-friendly; fully random ids (e.g. UUIDv4) scatter them. In practice this only matters for very hot write/read paths or huge collections.

## Transactions

```go
tx, _ := db.WriteTx(ctx)
