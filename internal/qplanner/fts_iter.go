package qplanner

import (
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// ScoreField is the virtual field name under which a full-text query exposes the
// per-document BM25 relevance score. It is injected into the in-flight parsed
// document so the existing FilterIter/SortIter can read it like any field, and
// is surfaced on the public iterator via Score(). It is the FTS analog of
// DistanceField for vector queries.
const ScoreField = "_score"

// FtsCandidate is one ranked full-text result handed to the planner by the
// search closure: the document's data-namespace key and its BM25 score.
type FtsCandidate struct {
	DocId []byte
	Score float64
}

// FtsCandidateStream yields ranked full-text candidates one at a time, in
// descending-score order. The returned DocId is only valid until the next
// Next call (consumers copy what they retain), which lets the search keep all
// per-candidate state in pooled buffers: a query's allocation cost is
// O(candidates consumed), not O(documents matched). Close releases the pooled
// search state and must be called exactly once.
type FtsCandidateStream interface {
	Next() (docId []byte, score float64, ok bool, err error)
	Close()
}

// FtsSearchFunc runs the full-text search on the given read tx and returns a
// stream of matched documents ranked by score. Supplied by the quarrydb layer
// so qplanner stays free of any fts/analyzer dependency (mirrors
// VectorSearchFunc). A nil stream means no matches.
type FtsSearchFunc func(tx *btree.ReadTx) (FtsCandidateStream, error)

// FtsQuerySpec directs BuildPlan to build a full-text-search plan: the $text
// predicate is enforced either by an FtsIter source (driver form) or by an
// FtsProbeIter over another access path (probe form); buildTextPlan picks the
// cheaper by cost.
type FtsQuerySpec struct {
	Search FtsSearchFunc
	// Probe opens the per-document verifier for the probe form; nil means only
	// the driver plan is legal.
	Probe FtsProbeFunc
	// StatsFn fills Stats on the plan's read tx (called once by the query
	// compiler); a failure leaves Stats zero (Valid == false) and the plan
