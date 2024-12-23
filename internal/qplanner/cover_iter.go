package qplanner

import (
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/query"
)

// CoverIter handles fixed-point lookups where Start == End in bounds.
// Uses single-shot btree SeekKey + prefix comparison to find matching entries.
type CoverIter struct {
	Source  *CursorSource
	IdxInfo *IndexInfo
	Bounds  query.Bounds
	// ScalarProven mirrors CBOIndex.ScalarProven (see IndexIter).
	ScalarProven bool

	multiKeyProbed bool // lazy: probe runs on the first Next when len(Bounds) > 1
	hasMultiKey    bool

	idx     int
	keyBuf  []byte // reusable buffer for SeekKey results
	seekBuf []byte // reusable buffer for the padded seek key (inverted tail)
}

func (it *CoverIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	// A unique index CAN hold array entries (each element unique across docs),
	// so a multi-bound $in can match the SAME doc through several of its array
	// values. Tag yielded entries multiKey so the DocDedupIter wrapped around
	// multi-bound lookups (and any DocDedup consumer) collapses the
	// cross-bound repeats. Dedup keys on docId, so a conservative
	// index-level true never merges distinct docs. Single-bound lookups can't
	// straddle bounds, so they keep the zero-cost multiKey=false.
	if len(it.Bounds) > 1 && !it.multiKeyProbed {
		if len(it.IdxInfo.FieldNames) > 1 {
			// The probe detects the whole-array tag at byte 0 of the key —
			// field 0 only. A compound index's array field can sit at any
			// position (mid-key tags are unreachable by a prefix seek), so
			// probing would FALSE-NEGATIVE on e.g. (a, arrayField) and let
