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
