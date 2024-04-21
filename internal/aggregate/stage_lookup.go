package aggregate

import (
	"bytes"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// LookupFunc serves one $lookup point read: key is the anyenc-marshaled
// primary-key value, buf is stage-owned scratch (DocBuf + Parser) the
// implementation fetches and parses the stored document with — the returned
// value stays valid until the same buf is reused. (nil, nil) means no document
// has that key. Injected by the root package at Build time: the reads must run
// against the same snapshot the pipeline streams from, and internal/aggregate
// cannot import the root package to reach it.
type LookupFunc func(key []byte, buf *syncpool.DocBuffer) (*anyenc.Value, error)

// Env carries execution-environment hooks injected at Build time.
type Env struct {
	// Lookup resolves $lookup point reads. Required when the pipeline
	// contains a LookupSpec; Build rejects the spec without it.
	Lookup LookupFunc
}

// LookupStage implements the self-join $lookup: for each row it resolves the
// localField value(s) as primary keys of the aggregated collection and
// overlays the matched full documents onto the row as the "as" field — always
// an array (Mongo semantics), empty when nothing matches, replacing any
// existing field.
//
// A missing or null local value yields an empty array: the primary key is
// never null, so Mongo's null-matching join cannot apply here. An array local
// value is set membership: elements are deduplicated by first occurrence and
// the output keeps first-occurrence order (Mongo leaves the order
// unspecified). An element of a type no stored key has simply doesn't match.
//
// Fetched documents live in stage-owned per-slot buffers reused every row —
// zero steady-state allocations once the slot count reaches the row's match
// count high-water mark.
type LookupStage struct {
	Src    Stage
	Spec   LookupSpec
	Lookup LookupFunc

	// resetArena: see ProjectStage.resetArena.
	resetArena bool
	// undoOverlay: restore the previous row's "as" slot before pulling the
	// next one (upstream $unwind re-emits the same document).
	undoOverlay bool

	bufs []*syncpool.DocBuffer // one per matched doc of the current row
