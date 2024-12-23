package qplanner

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// SortIter collects all results from the source iterator, fetches documents,
// computes sort keys, sorts in memory, then yields results in sorted order.
// When TopK > 0, uses a max-heap of size TopK to keep only the smallest K entries,
// reducing sort from O(N log N) to O(N log K) and memory from O(N) to O(K) entries.
//
// Arena bounding: a row's packed sort-key + docId is built in the arena's spare
// tail capacity and kept ONLY when the row enters/stays in the top-K heap
// (matching SQLite's pushOntoSorter in select.c, which inserts a record into the
// sorter AFTER the LIMIT eviction so "loser" rows are never materialized;
// vdbesort.c notes the sorter holds <= LIMIT+OFFSET records). A losing row
// simply truncates the tail back — zero retained bytes, zero allocation. When a
// smaller row evicts the heap root and the root's vacated slot is exactly the
// new row's size, the row overwrites that slot in place (reuse, no growth);
// otherwise the row stays at the tail and the root's bytes become dead, later
// reclaimed by a compaction guard that rebuilds the arena from the live entries
// when fragmentation grows large. This keeps the arena's high-water mark O(K)
// without any per-eviction memmove. With TopK <= 0 (full sort) every row is
// materialized, as before.
type SortIter struct {
	Source  Iterator
	Data    *CursorSource
	Sorter  query.Sort
	Buf     *syncpool.DocBuffer
	Plan    *Plan
	TopK    int // if > 0, keep only the top K entries (limit + offset)
	arena   []byte
	entries []sortEntry
	idx     int
	// liveBytes is the sum of keyLen over the entries currently in the heap.
	// Used by the compaction guard to detect when arena waste (dead bytes left
	// by evicted entries whose slot could not be reused in place) is large.
	liveBytes       int
	order           []int // reusable scratch: live-entry indices sorted by arena offset (compaction)
	PartiallySorted bool  // leading index fields match sort order; pdqsort benefits automatically
	inited          bool
	// rawSorter is Sorter's RawSort fast path, resolved once in collectAndSort.
	// When the source yields no pre-parsed document, the sort key is built by
	// seeking the sort fields' raw fragments instead of parsing the whole
	// document (see appendSortKey). rawFallbacks counts consecutive documents
	// the raw path could not handle (e.g. an array container on the sort
	// path); after a few the fast path is disabled for the rest of this sort —
	// field shapes are homogeneous within a collection, so early fallbacks
	// predict wasted walks on every remaining document.
	rawSorter    query.RawSort
	rawFallbacks int
}

// sortRawFallbackMax disables the raw sort-key path after this many
// consecutive unhandled documents.
const sortRawFallbackMax = 8

type sortEntry struct {
	off      uint32   // offset into arena
	keyLen   uint16   // total length (sort key + docId suffix)
	docLen   uint16   // docId length (trailing portion)
	multiKey uint8    // 1 = upstream marked this entry multiKey; 0 = unique. Forwarded as-is on emit so consumer-side DocDedup can skip the seen-set for unique streams.
	_        [3]uint8 // explicit padding so the struct size stays predictable across archs
}

func (it *SortIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	if !it.inited {
		it.inited = true
		if err := it.collectAndSort(); err != nil {
			return nil, nil, false, err
		}
	}

	if it.idx >= len(it.entries) {
		return nil, nil, false, nil
	}
