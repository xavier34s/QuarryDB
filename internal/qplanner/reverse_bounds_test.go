package qplanner

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// encNum returns the ascending anyenc encoding of an integer (as a query bound
// value would carry it).
func encNum(n int) []byte {
	return anyenc.AppendAnyValue(nil, int64(n))
}

func invAll(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		out[i] = ^c
	}
	return out
}

// TestComputeIndexBounds_ReverseSingleField (Group B) verifies the reverse
// bound transform: for a reverse single field each operator's ascending-space
// bound is bitwise-inverted AND Start/End swapped, with open ends swapping
// sides. The result must be sorted/merged so IndexIter walks it in cursor order.
func TestComputeIndexBounds_ReverseSingleField(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"b"}, Reverse: []bool{true}}
	k := encNum(5)

	t.Run("eq", func(t *testing.T) {
		bounds, _ := ComputeIndexBounds(idx, buildBoundsResult(idx, query.MustParseCondition(`{"b":5}`)))
		require.Len(t, bounds, 1)
		assert.Equal(t, invAll(k), []byte(bounds[0].Start))
		assert.Equal(t, invAll(k), []byte(bounds[0].End))
		assert.True(t, bounds[0].StartInclude)
		assert.True(t, bounds[0].EndInclude)
	})
	// Ordering ops are clamped to the operand's type bracket: the number
	// bracket is [0x02, 0x03) in ascending space. Both edges are mid-value
	// prefixes in inverted space and map to the successor of the inverted
	// tag: the upper edge 0x03 to succ(^0x03) = 0xFD as an INCLUSIVE Start
	// (every number key extends it, nothing else does), the lower edge 0x02
	// to succ(^0x02) = 0xFE as an exclusive End.
	hiEdgeSucc := []byte{^byte(anyenc.TypeNumber+1) + 1}
	loEdgeSucc := []byte{^byte(anyenc.TypeNumber) + 1}
	t.Run("gt_becomes_hi_edge_start_to_inv_excl_end", func(t *testing.T) {
		// Gt 5 ascending = (5, 0x03). Inverted+swapped = [succ(^0x03), ^5).
		bounds, _ := ComputeIndexBounds(idx, buildBoundsResult(idx, query.MustParseCondition(`{"b":{"$gt":5}}`)))
		require.Len(t, bounds, 1)
		assert.Equal(t, hiEdgeSucc, []byte(bounds[0].Start))
		assert.True(t, bounds[0].StartInclude)
