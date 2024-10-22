package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tb runs TightIndexBounds over a parsed condition.
func tb(t *testing.T, cond, field string) (Bounds, bool) {
	t.Helper()
	f, err := ParseCondition(cond)
	require.NoError(t, err)
	return TightIndexBounds(f, field)
}

func TestTightIndexBounds_TwoSidedRange(t *testing.T) {
	// The headline two-sided-range shape: both ends must survive.
	bs, empty := tb(t, `{"a":{"$gt":10,"$lt":20}}`, "a")
	require.False(t, empty)
	require.Len(t, bs, 1)
	assert.Equal(t, []byte(newBoundKey(10)), []byte(bs[0].Start))
	assert.Equal(t, []byte(newBoundKey(20)), []byte(bs[0].End))
	assert.False(t, bs[0].StartInclude)
	assert.False(t, bs[0].EndInclude)

	// The $and-array spelling produces the same interval.
	bs2, empty2 := tb(t, `{"$and":[{"a":{"$gt":10}},{"a":{"$lt":20}}]}`, "a")
	require.False(t, empty2)
	require.Len(t, bs2, 1)
	assert.Equal(t, bs.String(), bs2.String())

	// ...and so does a nested $and.
	bs3, empty3 := tb(t, `{"a":{"$gt":10},"$and":[{"a":{"$lt":20}}]}`, "a")
	require.False(t, empty3)
	assert.Equal(t, bs.String(), bs3.String())
}

func TestTightIndexBounds_InIntersectsRange(t *testing.T) {
	// $in point set filtered by a range: {5,10} survive from {1,5,10}.
	bs, empty := tb(t, `{"a":{"$in":[1,5,10],"$gte":5}}`, "a")
	require.False(t, empty)
	require.Len(t, bs, 2)
	assert.Equal(t, []byte(newBoundKey(5)), []byte(bs[0].Start))
	assert.Equal(t, []byte(newBoundKey(10)), []byte(bs[1].Start))
}

func TestTightIndexBounds_NeSplitsInterval(t *testing.T) {
	// $ne carves a hole: (1,9) minus {5} = (1,5) U (5,9).
	bs, empty := tb(t, `{"a":{"$gt":1,"$lt":9,"$ne":5}}`, "a")
	require.False(t, empty)
	require.Len(t, bs, 2)
	assert.Equal(t, []byte(newBoundKey(1)), []byte(bs[0].Start))
	assert.Equal(t, []byte(newBoundKey(5)), []byte(bs[0].End))
	assert.False(t, bs[0].EndInclude)
	assert.Equal(t, []byte(newBoundKey(5)), []byte(bs[1].Start))
	assert.False(t, bs[1].StartInclude)
	assert.Equal(t, []byte(newBoundKey(9)), []byte(bs[1].End))
}

func TestTightIndexBounds_ContradictionIsEmptyNotUnsat(t *testing.T) {
	// Provably-empty VALUE set — but per array semantics the FILTER can still
	// match ({a:[6,1]}: 6>5 via one element, 1<3 via another), so empty must
	// be an explicit flag with nil bounds, never a len==0 "unconstrained".
	bs, empty := tb(t, `{"a":{"$gt":5,"$lt":3}}`, "a")
	assert.True(t, empty)
	assert.Nil(t, bs)

	bs, empty = tb(t, `{"a":{"$in":[1,2],"$gte":5}}`, "a")
	assert.True(t, empty)
	assert.Nil(t, bs)

	// The wide channel keeps its over-approximation for the same filters.
	f := MustParseCondition(`{"a":{"$gt":5,"$lt":3}}`)
	assert.NotEmpty(t, f.IndexBounds("a", nil),
		"wide IndexBounds must stay a sound over-approximation")
}

func TestTightIndexBounds_UnrelatedFieldAndOtherNodes(t *testing.T) {
	// Field not referenced: no contribution, NOT empty.
	bs, empty := tb(t, `{"b":{"$gt":5,"$lt":3}}`, "a")
	assert.False(t, empty)
	assert.Empty(t, bs)

	// Non-contributing conjuncts ($exists adds no bounds) are unconstrained —
