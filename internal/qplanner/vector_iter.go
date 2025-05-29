package qplanner

import (
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// DistanceField is the virtual field name under which a vector query exposes the
// per-document distance. It is injected into the in-flight parsed document so
// the existing FilterIter/SortIter can read it like any field, and is surfaced
// on the public iterator via Distance().
const DistanceField = "_distance"

// VectorCandidate is one ANN result handed to the planner by the search closure.
type VectorCandidate struct {
	DocId    []byte
	Distance float32
}

// VectorSearchFunc runs the ANN search on the given read tx and returns up to ef
// candidates. Supplied by the quarrydb layer so qplanner stays free of any
// vindex dependency.
type VectorSearchFunc func(tx *btree.ReadTx, query []float32, ef int) ([]VectorCandidate, error)

// VectorQuerySpec directs BuildPlan to build a vector-search ($knn) plan. When
// present it is the SOLE source — all range-index/CBO selection is bypassed.
type VectorQuerySpec struct {
	Query []float32
	// K is the $knn clause's mandatory neighbour count: the k-cut
	// (LimitIter{Limit:K}) sits after the residual filter and before any user
	// sort, bounding the denoted set to at most K documents on every verb.
	K  int
	Ef int
	// IndexName is the resolved vector index, reported by Explain.
	IndexName string
	Search    VectorSearchFunc
	// NeedDistances gates ONLY the Plan.Distances sidecar (Iterator.Distance()
	// on the read verb). injectDistance is unconditional: the residual filter
	// reads _distance from Plan.DocParsed on every verb, so gating the
	// injection would turn a {"_distance":{"$lt":x}} residual into match-all
	// (Comp.Ok(nil) is true for $lt against null) on Count/Update/Delete.
	NeedDistances bool
	// TotallyOrdered is true when Search returns candidates in (distance, docId)
