package qplanner

import (
	"bytes"
	"fmt"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// IndexIter iterates over an index namespace using bounds.
// key = indexFields + docId for both unique and non-unique indexes.
type IndexIter struct {
	Source   *CursorSource
	IdxInfo  *IndexInfo
	cursor   *btree.Cursor
	Bounds   query.Bounds
	boundIdx int
	Reverse  bool
	started  bool

	// PointLookup mirrors CBOIndex.PointLookup: true iff every original bound
	// was an equality (Start == End) before AdjustBoundsForNonUnique widened
	// the End. CountEntries uses it to gate the single-field canonical-key
	// probe — the probe is a valid multi-key detector only when the indexed
	// value sits at byte position 0 of the key (single-field PointLookup).
	PointLookup bool

	// FullKeyBound is true when the bound chain pins EVERY index field with an
	// EQUALITY (PointLookup && BoundFields == len(FieldNames)). Within-doc
	// value dedup in index.writeValues guarantees at most one entry per doc
	// per full key tuple, so a full-key point bound admits no per-doc fan-out
	// even on a multikey index — CountEntries' page-batch stays exact. A
	// trailing RANGE bound does NOT qualify: several suffix elements of one
	// doc can fall inside the range.
	FullKeyBound bool

	// ScalarProven mirrors CBOIndex.ScalarProven: the index provably holds no
	// fan-out entries in this snapshot (sticky multikey flag, index.go
	// isScalarProven). False means "unknown or multikey" — CountEntries then
	// takes the per-entry dedup walk for compound prefix bounds.
	ScalarProven bool

	// indexHasMultiKey caches the canonical-key probe result for the lifetime
	// of this iterator (set lazily on the first CountEntries dispatch that
	// needs it). Per-IndexIter; never shared across goroutines.
	indexHasMultiKeyProbed bool
	indexHasMultiKey       bool

	// pendingCurrent is set by skipOffset after it positions the cursor
	// directly on the first row to emit. When true, the next Next() call
	// returns the entry at the current cursor position WITHOUT advancing
	// first (it then clears the flag). This makes the handoff from a
	// cursor-level offset skip to normal iteration off-by-one-safe across
	// page boundaries: skipOffset leaves the cursor on the target entry
	// rather than one-before it.
	pendingCurrent bool
}

func (it *IndexIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	perf := perfCountersEnabled()
	var start time.Time
	if perf {
		start = time.Now()
		qpPerf.indexNextCalls.Add(1)
	}
	defer func() {
		if perf {
			qpPerf.indexNextNs.Add(uint64(time.Since(start).Nanoseconds()))
			if docId != nil {
				qpPerf.indexYields.Add(1)
			}
		}
	}()

	if it.cursor == nil {
		it.cursor = it.Source.NewCursor()
	}

	// No bounds: full index scan
	if len(it.Bounds) == 0 {
		return it.nextNoBounds()
	}

	for {
		if it.boundIdx >= len(it.Bounds) {
			return nil, nil, false, nil
		}

		// boundIdx counts consumed intervals; the list is ascending-sorted, so
		// a reverse scan consumes it from the top — otherwise global descending
		// order breaks across intervals and Limit keeps the wrong rows.
		bi := it.boundIdx
		if it.Reverse {
			bi = len(it.Bounds) - 1 - it.boundIdx
		}
		b := it.Bounds[bi]

		if !it.started {
			it.started = true
			if it.Reverse {
				if len(b.End) > 0 {
					if err = it.cursor.Seek(b.End); err != nil {
						return nil, nil, false, err
					}
					if !it.cursor.Valid() {
						if err = it.cursor.Last(); err != nil {
							return nil, nil, false, err
						}
					} else {
						// Check if we need to back up (Seek finds >=)
						k, kerr := it.cursor.Key()
						if kerr != nil {
							return nil, nil, false, kerr
						}
						cmp := bytes.Compare(k, b.End)
						if cmp > 0 || (cmp == 0 && !b.EndInclude) {
							if err = it.cursor.Previous(); err != nil {
								return nil, nil, false, err
							}
						}
					}
				} else {
					if err = it.cursor.Last(); err != nil {
						return nil, nil, false, err
					}
				}
			} else {
				if len(b.Start) > 0 {
					if err = it.cursor.Seek(b.Start); err != nil {
						return nil, nil, false, err
					}
					if it.cursor.Valid() && !b.StartInclude {
						k, kerr := it.cursor.Key()
						if kerr != nil {
							return nil, nil, false, kerr
						}
						if bytes.Equal(k, b.Start) {
							if err = it.cursor.Next(); err != nil {
								return nil, nil, false, err
							}
						}
					}
				} else {
					if err = it.cursor.First(); err != nil {
						return nil, nil, false, err
					}
				}
			}
		} else {
			if it.Reverse {
				if err = it.cursor.Previous(); err != nil {
					return nil, nil, false, err
				}
