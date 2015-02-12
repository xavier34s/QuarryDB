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
