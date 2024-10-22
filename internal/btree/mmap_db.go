//go:build (linux || darwin) && (amd64 || arm64)

package btree

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
)

// errMmapNotRealFile signals that the active fileHandle is not the real OS
// file (e.g. a custom VFS File injected for fault injection), so there is no
// raw fd whose bytes are guaranteed to equal its ReadAt. Mmap is disabled and
// reads fall back to File.ReadAt — the analogue of SQLite leaving bUseFetch=0
// when the VFS lacks xFetch (pager.c:3536-3539 pagerFixMaplimit).
var errMmapNotRealFile = errors.New("btree: mmap unavailable: file is not a real OS file")

// dbMmap holds the optional mmap region for the database file. When
// enabled, reads of any offset within [0, curSize) memcpy from the
// mapping instead of calling pread. Writes go through WriteAt and are
// coherent via the OS unified page cache (linux/darwin).
//
// Modeled on SQLite's unixFile mmap fields (sqlitec/src/os_unix.c:272-275):
//   - maxSize   ~ mmapSizeMax   (configured cap; 0 disables)
//   - region    ~ pMapRegion    (the base pointer of the mapping)
//   - len(region) ~ mmapSize    (bytes currently addressable)
//
// Unlike SQLite, we do NOT expose a zero-copy fetch — callers copy bytes
// out. That skips SQLite's nFetchOut reference counting
// (os_unix.c:5750-5772 unixUnfetch) at the cost of not saving the memcpy.
// Measurement shows pread-syscall overhead dominates on large-blob reads,
// so the memcpy cost is secondary.
type dbMmap struct {
	mu      sync.RWMutex
	file    fileHandle
	region  []byte // mmap'd bytes; len() == curSize
	maxSize int64  // configured cap (Config.MmapSize)
}

// newDBMmap returns a disabled dbMmap when maxSize <= 0 (SQLite
// PRAGMA mmap_size = 0 equivalent). Callers invoke fetch() which
// returns (nil, false) when disabled, and fall back to ReadAt.
