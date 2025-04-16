package aggregate

import (
	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// UnwindStage emits one row per element of an array field, replacing the
// array with the current element by mutating the document in place: the
// element values stay alive because they belong to the original (detached)
// array value, while the document's field slot is repointed per emission.
// No arena allocations, no document rebuild.
//
// Before pulling the next source row the original array is restored into the
// field slot. An upstream stage may hold and re-emit the same document
// (another $unwind multiplying rows does), so leaving the field pointing at
// the last element would corrupt every later row of that document.
//
// Mongo semantics: missing / null / empty array drop the document (unless
// PreserveNullAndEmptyArrays, which emits it as-is — with the field removed
// for an empty array); a non-array value passes through unchanged.
type UnwindStage struct {
	Src                        Stage
	Field                      string
	Path                       []string
	PreserveNullAndEmptyArrays bool

	cur *anyenc.Value // current source document, nil when exhausted
	arr []*anyenc.Value
	idx int

	// mutated/mutatedVal track the document whose field slot this stage
	// repointed (or deleted), and the original array to put back.
