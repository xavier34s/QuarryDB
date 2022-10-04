package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/query"
)

// A forward (ascending-stored) tail must turn an exclusive Start into the
// enc(v)‖0xFF inclusive pad: entry keys are enc(v)‖suffix and the seek's
// byte-equality skip never removes them, so without the pad $gt v admits v.
func TestFinalizeIndexBounds_ForwardExclusiveStartPad(t *testing.T) {
	k := encNum(5)
	idx := &CBOIndex{
		Info:        &IndexInfo{FieldNames: []string{"a"}, Reverse: []bool{false}},
		Reverse:     []bool{false},
		BoundFields: 1,
	}

	t.Run("gt pads to inclusive 0xff", func(t *testing.T) {
		idx.Bounds = query.Bounds{{Start: k}}
		dedup := finalizeIndexBounds(idx)
		require.Len(t, idx.Bounds, 1)
		assert.Equal(t, append(append([]byte{}, k...), 0xff), []byte(idx.Bounds[0].Start))
		assert.True(t, idx.Bounds[0].StartInclude)
		assert.Empty(t, idx.Bounds[0].End)
		// CanonicalKeyDedupIter tests least keys against the same padded set.
		assert.Equal(t, idx.Bounds, dedup)
	})
	t.Run("gte and ends untouched", func(t *testing.T) {
		in := query.Bounds{
			{Start: k, StartInclude: true},
			{End: k},
			{End: append(append([]byte{}, k...), 0xff), EndInclude: true},
		}
		idx.Bounds = in
		finalizeIndexBounds(idx)
		assert.Equal(t, in, idx.Bounds, "no exclusive Start: bounds returned as-is")
	})
