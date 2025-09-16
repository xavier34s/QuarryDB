package query

import (
	"bytes"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

func TestComp(t *testing.T) {
	a := &anyenc.Arena{}
	t.Run("eq", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpEq, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(1), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(2), nil))
			assert.False(t, cmp.Ok(a.NewNumberInt(0), nil))
			assert.False(t, cmp.Ok(a.NewNumberInt(-1), nil))
			assert.False(t, cmp.Ok(a.NewString("1"), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			assert.Equal(t, Bound{
				Start:        anyenc.AppendAnyValue(nil, 1),
				End:          anyenc.AppendAnyValue(nil, 1),
				StartInclude: true,
				EndInclude:   true,
			}, bs[0])
		})
	})
	t.Run("eq_array", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpEq, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(anyenc.MustParseJson(`[3,2,1]`), nil))
			assert.True(t, cmp.Ok(anyenc.MustParseJson(`[1]`), nil))
			assert.True(t, cmp.Ok(anyenc.MustParseJson(`[1,2]`), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(anyenc.MustParseJson(`[]`), nil))
			assert.False(t, cmp.Ok(anyenc.MustParseJson(`[0,2,3]`), nil))
			assert.False(t, cmp.Ok(a.NewNumberInt(-1), nil))
			assert.False(t, cmp.Ok(anyenc.MustParseJson(`["1",2]`), nil))
		})
		t.Run("array-array", func(t *testing.T) {
			aCmp := Comp{CompOp: CompOpEq, EqValue: anyenc.MustParseJson(`[1,2,3]`).MarshalTo(nil)}
			assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[1,2,3]`), nil))
			assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[[1,2,3], 1]`), nil))
		})
		t.Run("empty array", func(t *testing.T) {
			aCmp := Comp{CompOp: CompOpEq, EqValue: anyenc.MustParseJson(`[]`).MarshalTo(nil)}
			assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[]`), nil))
		})
	})
	t.Run("ne", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpNe, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(2), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(0), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(-1), nil))
			assert.True(t, cmp.Ok(anyenc.MustParseJson(`[0,2,3]`), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(1), nil))
			assert.False(t, cmp.Ok(anyenc.MustParseJson(`[0,1,3]`), nil))
		})
		t.Run("array-array", func(t *testing.T) {
			aCmp := Comp{CompOp: CompOpNe, EqValue: anyenc.MustParseJson(`[1,2,3]`).MarshalTo(nil)}
			assert.False(t, aCmp.Ok(anyenc.MustParseJson(`[1,2,3]`), nil))
			assert.False(t, aCmp.Ok(anyenc.MustParseJson(`[[1,2,3], 1]`), nil))
			assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[1,2]`), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			require.Len(t, bs, 2)
			assert.Equal(t, Bounds{
				{
					End: anyenc.AppendAnyValue(nil, 1),
				},
				{
					Start: anyenc.AppendAnyValue(nil, 1),
				},
			}, bs)
		})
	})
	t.Run("gt", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpGt, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(2), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(3), nil))
			assert.True(t, cmp.Ok(a.NewNumberFloat64(1.1), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(1), nil))
			assert.False(t, cmp.Ok(a.NewNumberInt(0), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			assert.Equal(t, Bounds{
				{
					Start:   anyenc.AppendAnyValue(nil, 1),
					End:     []byte{byte(anyenc.TypeNumber) + 1},
					endEdge: true,
				},
			}, bs)
		})
	})
	t.Run("gte", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpGte, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(2), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(3), nil))
			assert.True(t, cmp.Ok(a.NewNumberFloat64(1), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(0), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			assert.Equal(t, Bounds{
				{
					Start:        anyenc.AppendAnyValue(nil, 1),
					StartInclude: true,
					End:          []byte{byte(anyenc.TypeNumber) + 1},
					endEdge:      true,
				},
			}, bs)
		})
	})
	t.Run("lt", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpLt, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(0), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(-1), nil))
			assert.True(t, cmp.Ok(a.NewNumberFloat64(0.9), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(1), nil))
			assert.False(t, cmp.Ok(a.NewNumberInt(2), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			assert.Equal(t, Bounds{
				{
					Start:        []byte{byte(anyenc.TypeNumber)},
					StartInclude: true,
					End:          anyenc.AppendAnyValue(nil, 1),
					startEdge:    true,
				},
			}, bs)
		})
	})
	t.Run("lte", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpLte, EqValue: anyenc.AppendAnyValue(nil, 1)}
		t.Run("true", func(t *testing.T) {
			assert.True(t, cmp.Ok(a.NewNumberInt(1), nil))
			assert.True(t, cmp.Ok(a.NewNumberInt(0), nil))
			assert.True(t, cmp.Ok(a.NewNumberFloat64(0.9), nil))
		})
		t.Run("false", func(t *testing.T) {
			assert.False(t, cmp.Ok(a.NewNumberInt(2), nil))
		})
		t.Run("bounds", func(t *testing.T) {
			bs := cmp.IndexBounds("", nil)
			assert.Equal(t, Bounds{
				{
					Start:        []byte{byte(anyenc.TypeNumber)},
					StartInclude: true,
					End:          anyenc.AppendAnyValue(nil, 1),
					EndInclude:   true,
					startEdge:    true,
				},
			}, bs)
		})
	})
	t.Run("with buf", func(t *testing.T) {
		cmp := Comp{CompOp: CompOpEq, EqValue: anyenc.AppendAnyValue(nil, 1)}
		docBuf := &syncpool.DocBuffer{}
		assert.True(t, cmp.Ok(a.NewNumberInt(1), docBuf))
		assert.False(t, cmp.Ok(a.NewNumberInt(-1), docBuf))
		assert.False(t, cmp.Ok(a.NewString("1"), docBuf))
		assert.True(t, cmp.Ok(anyenc.MustParseJson(`[3,2,1]`), docBuf))
		assert.True(t, cmp.Ok(anyenc.MustParseJson(`[1]`), docBuf))
		assert.False(t, cmp.Ok(anyenc.MustParseJson(`[]`), docBuf))
		assert.False(t, cmp.Ok(anyenc.MustParseJson(`[0,2,3]`), docBuf))

		aCmp := Comp{CompOp: CompOpEq, EqValue: anyenc.MustParseJson(`[1,2,3]`).MarshalTo(nil)}
		assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[1,2,3]`), docBuf))
		assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[[1,2,3], 1]`), docBuf))

		aCmp = Comp{CompOp: CompOpEq, EqValue: anyenc.MustParseJson(`[]`).MarshalTo(nil)}
		assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[]`), docBuf))
		assert.False(t, aCmp.Ok(anyenc.MustParseJson(`[1]`), docBuf))

		cmp = Comp{CompOp: CompOpNe, EqValue: anyenc.AppendAnyValue(nil, 1)}
		assert.True(t, cmp.Ok(a.NewNumberInt(0), docBuf))
		assert.True(t, cmp.Ok(a.NewNumberInt(-1), docBuf))
		assert.True(t, cmp.Ok(anyenc.MustParseJson(`[0,2,3]`), docBuf))
		assert.False(t, cmp.Ok(anyenc.MustParseJson(`[0,1,3]`), docBuf))

		aCmp = Comp{CompOp: CompOpNe, EqValue: anyenc.MustParseJson(`[1,2,3]`).MarshalTo(nil)}
		assert.False(t, aCmp.Ok(anyenc.MustParseJson(`[1,2,3]`), docBuf))
		assert.False(t, aCmp.Ok(anyenc.MustParseJson(`[[1,2,3], 1]`), docBuf))
		assert.True(t, aCmp.Ok(anyenc.MustParseJson(`[1,2]`), docBuf))
	})
}

func TestAnd(t *testing.T) {
	f, err := ParseCondition(`{"a":1, "b":"2"}`)
	require.NoError(t, err)
	t.Run("ok", func(t *testing.T) {
		assert.True(t, f.Ok(anyenc.MustParseJson(`{"a":1,"b":"2","c":4}`), nil))
		assert.False(t, f.Ok(anyenc.MustParseJson(`{"a":2,"b":"2","c":4}`), nil))
		assert.False(t, f.Ok(anyenc.MustParseJson(`{"a":1,"b":2,"c":4}`), nil))
	})
	t.Run("bounds", func(t *testing.T) {
		bs := f.IndexBounds("a", nil)
		require.Len(t, bs, 1)

		bs = f.IndexBounds("z", nil)
		assert.Nil(t, bs)
	})
}

// TestAndIndexBounds_SameFieldOverApprox pins the contract: And.IndexBounds
// returns a SOUND OVER-APPROXIMATION (the first contributing conjunct's bounds),
// NOT the intersection. Intersecting would be unsound for array/multi-key fields
// (see And.IndexBounds and TestQueryCount_ArrayTwoSidedRange). Here two range
// conjuncts on "a" yield just the first, [5, <number-bracket-end>), a superset a
// FilterIter trims.
func TestAndIndexBounds_SameFieldOverApprox(t *testing.T) {
	f, err := ParseCondition(`{"$and":[{"a":{"$gte":5}},{"a":{"$lte":10}}]}`)
	require.NoError(t, err)
	bs := f.IndexBounds("a", nil)
	require.Len(t, bs, 1)
	assert.Equal(t, []byte(newBoundKey(5)), []byte(bs[0].Start))
