package quarrydb

import (
	"context"
	"errors"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
)

// IndexSketchInspector exposes decoded sketch state for diagnostic and test
// use. It intentionally lives outside the DB interface — consumers opt in via
