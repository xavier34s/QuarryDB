package qplanner

import (
	"bytes"
	"sync"
	"unsafe"
)

// pooledSeenSet is a reusable, near-zero-allocation distinct-docId set for the
// multi-bound Count dedup path (IndexIter.countEntriesViaSeenSet).
//
// docId bytes are copied into fixed-size chunks that are NEVER reallocated, and
// the map is keyed on unsafe.String headers aliasing those chunk bytes. Because
// a chunk's backing array never moves once allocated, every key stays valid for
// the whole count even as later docIds are appended. The map is reused across
// counts via the clear() builtin (which retains its buckets), and the whole
// struct is pooled — so a warm set performs no allocations beyond the rare
// chunk/bucket growth.
//
// Reuse contract (reset): clear the map BEFORE rewinding the chunks, otherwise
// the now-stale keys would alias bytes the next count overwrites. Slices into a
// chunk (the unsafe.String keys) must never escape past the next reset(). Not
// safe for concurrent use; each count owns its set for the call's duration.
type pooledSeenSet struct {
	m      map[string]struct{}
	chunks [][]byte // fixed-capacity, never-moved backing arrays
	cur    int      // index of the chunk currently being filled
}

const seenChunkSize = 64 * 1024 // 64 KiB per chunk; far larger than any docId.

func newPooledSeenSet() *pooledSeenSet {
	return &pooledSeenSet{
		m:      make(map[string]struct{}),
		chunks: [][]byte{make([]byte, 0, seenChunkSize)},
	}
}

var seenSetPool = sync.Pool{New: func() any { return newPooledSeenSet() }}

// reset prepares the set for reuse. ORDER MATTERS: clear the map first, then
// rewind the chunks; otherwise stale keys would alias bytes we overwrite.
func (s *pooledSeenSet) reset() {
