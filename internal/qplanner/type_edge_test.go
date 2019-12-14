package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// A bracket edge stays marked through inversion and tuple concatenation, so
// a compound chain whose descending LAST field carries $gt/$gte keeps the
// exact successor Start with no +0x01 pad (which would drop every key whose
// first inverted payload byte is 0x00: doubles >= ~1e308, +Inf, NaN, ...).
func TestFinalizeIndexBounds_CompoundDescTail_EdgeUnpadded(t *testing.T) {
	info := &IndexInfo{FieldNames: []string{"k", "a"}, Reverse: []bool{false, true}}
	cond := query.MustParseCondition(`{"k":1,"a":{"$gt":5}}`)
	bounds, chainLen := ComputeIndexBounds(info, buildBoundsResult(info, cond))
	require.Equal(t, 2, chainLen)
	require.Len(t, bounds, 1)
	assert.True(t, bounds[0].StartIsTypeEdge())
	assert.False(t, bounds[0].EndIsTypeEdge())

	idx := &CBOIndex{Info: info, Reverse: info.Reverse, BoundFields: 2, Bounds: bounds}
	idx.Bounds = AdjustBoundsForNonUnique(idx.Bounds)
	finalizeIndexBounds(idx)
