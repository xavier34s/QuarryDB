package aggregate

import (
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// Sink stages ($merge, $out) materialize pipeline results into a collection.
// They are specs only — no executable Stage: the root package cuts the
// trailing sink off the pipeline (CutSink), drains the read part, and applies
// the buffered results through the collection write path. Both must be the
// last pipeline stage (enforced by ParsePipeline) and are rejected inside
// $facet (side-effect stages must not run fanned out over a shared scan).

// MergeWhenMatched selects $merge's action for a result document whose id
// already exists in the target. The zero value is the default ("merge").
type MergeWhenMatched uint8

const (
	// MergeMatchedMerge overlays the result's top-level fields onto the
	// existing document (missing fields keep their existing values).
	MergeMatchedMerge MergeWhenMatched = iota
	// MergeMatchedReplace replaces the existing document entirely.
	MergeMatchedReplace
	// MergeMatchedKeepExisting leaves the existing document untouched.
	MergeMatchedKeepExisting
	// MergeMatchedFail aborts the whole write, persisting nothing.
	MergeMatchedFail
)

var mergeMatchedNames = [...]string{"merge", "replace", "keepExisting", "fail"}

func (m MergeWhenMatched) String() string { return mergeMatchedNames[m] }

// MergeWhenNotMatched selects $merge's action for a result document whose id
// does not exist in the target. The zero value is the default ("insert").
type MergeWhenNotMatched uint8

const (
	// MergeNotMatchedInsert inserts the result document.
	MergeNotMatchedInsert MergeWhenNotMatched = iota
	// MergeNotMatchedDiscard drops the result document.
	MergeNotMatchedDiscard
	// MergeNotMatchedFail aborts the whole write, persisting nothing.
	MergeNotMatchedFail
)

var mergeNotMatchedNames = [...]string{"insert", "discard", "fail"}

func (m MergeWhenNotMatched) String() string { return mergeNotMatchedNames[m] }

// MergeSpec is a parsed $merge stage: upsert pipeline results into Into,
// keyed by the primary key "id" (the only supported "on"; enforced at parse
// time, mirroring $lookup's pk-only scope).
type MergeSpec struct {
	Into           string
	WhenMatched    MergeWhenMatched
	WhenNotMatched MergeWhenNotMatched
}

// OutSpec is a parsed $out stage: replace the contents of collection Coll
// with the pipeline results.
type OutSpec struct {
	Coll string
}

func (MergeSpec) stageSpec() {}
func (OutSpec) stageSpec()   {}

func (s MergeSpec) String() string {
	return fmt.Sprintf(`$merge {"into":%q,"on":"id","whenMatched":%q,"whenNotMatched":%q}`,
		s.Into, s.WhenMatched, s.WhenNotMatched)
}

func (s OutSpec) String() string { return fmt.Sprintf("$out %q", s.Coll) }

// SinkName returns the stage name of a sink spec ("$merge"/"$out"), or ""
// for any other spec.
func SinkName(s StageSpec) string {
	switch s.(type) {
	case MergeSpec:
