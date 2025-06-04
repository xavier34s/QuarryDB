package quarrydb

import (
	"context"
	"errors"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
)

// IndexSketchInspector exposes decoded sketch state for diagnostic and test
// use. It intentionally lives outside the DB interface — consumers opt in via
// type assertion so the main public API stays focused.
type IndexSketchInspector interface {
	InspectIndexSketch(ctx context.Context, collName, indexName string) (IndexSketchInfo, error)
}

// IndexSketchInfo is a read-only snapshot of an index's persisted sketch.
type IndexSketchInfo struct {
	Size     int      // buckets per level; normally qplanner.DefaultSketchSize
	Levels   int      // number of prefix levels (= number of index fields)
	DocCount uint64   // total documents tracked by this index
	Buckets  []uint64 // per-bucket frequency counts, len == Size*Levels; level L is Buckets[L*Size:(L+1)*Size]
}

// InspectIndexSketch returns the decoded on-disk sketch for the named index.
// Returns ErrIndexNotFound if no sketch bytes exist for that (collName, indexName).
// This reads the persisted sketch, not any in-memory state held by an open
