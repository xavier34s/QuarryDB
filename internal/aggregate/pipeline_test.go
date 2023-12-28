package aggregate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/query"
)

func TestSplitPrefix(t *testing.T) {
	t.Run("full canonical prefix", func(t *testing.T) {
		pre, rest := SplitPrefix(MustParsePipeline(`[
			{"$match": {"a": 1}},
			{"$sort": {"a": 1}},
			{"$skip": 5},
			{"$limit": 10},
			{"$group": {"_id": "$a"}}
		]`))
		assert.NotNil(t, pre.Filter)
		assert.NotNil(t, pre.Sort)
		assert.Equal(t, 5, pre.Skip)
		assert.Equal(t, 10, pre.Limit)
		require.Len(t, rest, 1)
		assert.IsType(t, GroupSpec{}, rest[0])
	})

	t.Run("contiguous matches folded into and", func(t *testing.T) {
		pre, rest := SplitPrefix(MustParsePipeline(`[
			{"$match": {"a": 1}},
			{"$match": {"b": 2}}
		]`))
		assert.IsType(t, query.And{}, pre.Filter)
		assert.Len(t, pre.Filter.(query.And), 2)
		assert.Empty(t, rest)
	})

	t.Run("match after sort stops pushdown", func(t *testing.T) {
		pre, rest := SplitPrefix(MustParsePipeline(`[
			{"$sort": {"a": 1}},
			{"$match": {"b": 2}},
			{"$limit": 3}
		]`))
		assert.Nil(t, pre.Filter)
		assert.NotNil(t, pre.Sort)
		require.Len(t, rest, 2)
		assert.IsType(t, MatchSpec{}, rest[0])
		assert.IsType(t, LimitSpec{}, rest[1])
	})

	t.Run("skip after limit stays in pipeline", func(t *testing.T) {
		pre, rest := SplitPrefix(MustParsePipeline(`[
			{"$limit": 10},
