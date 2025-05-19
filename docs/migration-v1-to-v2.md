# Migrating from v1 to v2

v2 uses a new storage engine and a new on-disk format. It **cannot open a v1
database file**. Moving to v2 means copying the data into a new file.

## Requirements

Migrate with **v1 ≥ v1.0.1**. Releases up to v0.4.7 read index metadata with
`Sparse` and `Unique` swapped, so a migration driven by `GetIndexes()` builds
unique indexes over fields that were never unique — failing on the first
duplicate — and silently drops the constraints that genuinely were unique.

## What changed

|             | v1                                   | v2                                 |
| ----------- | ------------------------------------ | ---------------------------------- |
| Import path | `github.com/xavier34s/QuarryDB`      | `github.com/xavier34s/QuarryDB/v2` |
| Engine      | SQLite, via `xavier34s/go-sqlite`     | in-tree btree/pager/WAL, pure Go   |
| File header | `SQLite format 3\0`                  | `quarrydb v2\0`, zero-padded to 16 bytes |
| Minimum Go  | 1.24                                 | 1.25                               |

The two are separate Go modules, so one binary may import both. That is what
makes an in-process migration possible.

## Detecting an already-migrated file

v1 reports a v2 file explicitly instead of failing with SQLite's opaque
"file is not a database". Both the current magic and the `BTree format 1\0` one
written by earlier v2 builds are recognised:

```go
_, err := v1.Open(ctx, path, nil)
if errors.Is(err, v1.ErrV2Database) {
	// already v2 — nothing to migrate
}
```

## Migrating

Documents are carried across as raw `anyenc` bytes. v2's `anyenc` is a superset
of v1's — the type tags and layouts of types 1–8 are identical, and v1 never
emitted anything else — so v1-encoded values parse unchanged in v2 with no
re-encoding.

```go
import (
	"context"
	"errors"
	"fmt"
	"os"

	v1 "github.com/xavier34s/QuarryDB"
	v2 "github.com/xavier34s/QuarryDB/v2"
	v2enc "github.com/xavier34s/QuarryDB/v2/anyenc"
)

const batchSize = 1000

// Report summarises a migration.
type Report struct {
	Collections int
	Documents   int
	// SkippedIndexes lists indexes that could not be rebuilt. Documents are
	// migrated regardless. With v1 >= v1.0.1 this should be empty; a non-empty
	// list means the source data genuinely violates the index.
	SkippedIndexes []SkippedIndex
}

type SkippedIndex struct {
	Collection string
	Index      v2.IndexInfo
	Err        error
}

// Migrate copies every collection, document and index from a v1 database into a
// new v2 database at dstPath. srcPath is left untouched.
func Migrate(ctx context.Context, srcPath, dstPath string) (Report, error) {
	var rep Report
	if srcPath == dstPath {
		return rep, errors.New("migrate: srcPath and dstPath must differ")
	}
	// v1.Open creates the database when the file is missing, so a mistyped
	// srcPath would otherwise "migrate" a fresh empty database over dstPath.
	if _, err := os.Stat(srcPath); err != nil {
		return rep, err
	}

	src, err := v1.Open(ctx, srcPath, nil)
	if err != nil {
		return rep, err // ErrV2Database if srcPath is already a v2 file
	}
	defer src.Close()

	// Build into a temp file and swap at the end, so an interrupted migration
	// never leaves a half-written database at dstPath.
	tmpPath := dstPath + ".tmp"
	removeDB(tmpPath)

	if err = build(ctx, src, tmpPath, &rep); err != nil {
		removeDB(tmpPath)
		return rep, err
	}

	// Rename replaces only the main file. A WAL left beside dstPath by an
	// earlier database would be replayed into the migrated file on first open.
	_ = os.Remove(dstPath + "-wal")
	_ = os.Remove(dstPath + "-wal-shm")
	if err = os.Rename(tmpPath, dstPath); err != nil {
		removeDB(tmpPath)
		return rep, err
	}
	removeDB(tmpPath)
	return rep, nil
}

func build(ctx context.Context, src v1.DB, path string, rep *Report) error {
	dst, err := v2.Open(ctx, path, nil)
	if err != nil {
		return err
	}
