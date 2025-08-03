package qplanner

import (
	"bytes"
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// FullScanIter scans the data namespace, applies a filter in memory,
// and optionally applies id-bounds to skip ranges.
type FullScanIter struct {
	Filter   query.Filter
	Source   *CursorSource
	Buf      *syncpool.DocBuffer
	Plan     *Plan // set by setPlanRef for doc value caching
	cursor   *btree.Cursor
	IDBounds query.Bounds
	boundIdx int
	Offset   int // batch-skip offset (only when Filter == nil)
	Reverse  bool
	started  bool
	// RawForSort hands each row's decoded document bytes to the SortIter
	// directly above via Plan.DocRaw instead of parsing it — the sort key is
	// then extracted by the RawSort seek path. Set by the planner only for a
	// filterless (nil/match-all) full scan feeding a RawSort sorter.
	RawForSort bool
	// rawFilter is Filter's RawFilter fast path, resolved once on the first
	// Next (see checkFilter). nil when Filter doesn't implement it. The raw
	// walk only pays off on REJECTED documents (accepted ones still get the
	// full parse, so for them the walk is pure overhead) — rawChecked/
	// rawAccepted track the accept rate and checkFilter permanently disables
	// the fast path when the filter accepts most of the scan (see
	// rawAcceptWarmup/rawAcceptCutoff).
	rawFilter   query.RawFilter
	rawChecked  int
	rawAccepted int
}

const (
	// rawAcceptWarmup is how many filter evaluations the raw fast path gets
	// before its accept rate is judged.
	rawAcceptWarmup = 64
	// rawAcceptCutoff disables the raw fast path when accepted/checked exceeds
	// 5/8. Break-even is around 70% acceptance (the skip-walk costs roughly a
	// third of a full parse); 62.5% keeps a safety margin. Documents the walk
	// could not decide (handled=false) count as accepted — they pay walk+parse
	// too, so an always-unhandled filter (e.g. $text) also disables quickly.
	rawAcceptCutoffNum, rawAcceptCutoffDen = 5, 8
)

func (it *FullScanIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	if it.cursor == nil {
		it.cursor = it.Source.NewCursor()
		if it.Reverse && len(it.IDBounds) > 0 {
			it.boundIdx = len(it.IDBounds) - 1
		}
		if rf, isRaw := it.Filter.(query.RawFilter); isRaw {
			it.rawFilter = rf
		}
	}

	if len(it.IDBounds) == 0 {
		return it.nextNoBounds()
	}
	return it.nextWithBounds()
}

func (it *FullScanIter) nextNoBounds() (key []byte, docId []byte, multiKey bool, err error) {
	for {
		if !it.started {
			it.started = true
			if it.Reverse {
				if err = it.cursor.Last(); err != nil {
					return nil, nil, false, err
				}
			} else {
				if err = it.cursor.First(); err != nil {
					return nil, nil, false, err
				}
			}
			// Batch-skip offset entries at the cursor level.
			// Offset is only set by the planner when there's no meaningful filter.
			if it.Offset > 0 && it.cursor.Valid() {
				if it.Reverse {
					err = it.cursor.SkipBackward(it.Offset)
				} else {
					err = it.cursor.Skip(it.Offset)
				}
				it.Offset = 0
				if err != nil {
					return nil, nil, false, err
				}
				if !it.cursor.Valid() {
					return nil, nil, false, nil
				}
				// Fall through to return the entry at the new position.
				k, err := it.cursor.Key()
				if err != nil {
					return nil, nil, false, err
				}
				// FullScan walks the data namespace; docId is the primary key — unique by construction.
				return k, k, false, nil
			}
		} else {
			if it.Reverse {
				if err = it.cursor.Previous(); err != nil {
					return nil, nil, false, err
				}
			} else {
				if err = it.cursor.Next(); err != nil {
					return nil, nil, false, err
				}
			}
		}

		if !it.cursor.Valid() {
			return nil, nil, false, nil
		}

		k, err := it.cursor.Key()
