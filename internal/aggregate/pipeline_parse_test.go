package aggregate

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

func TestParsePipeline(t *testing.T) {
	t.Run("not an array", func(t *testing.T) {
		_, err := ParsePipeline(`{"$match":{}}`)
		assert.ErrorContains(t, err, "must be an array")
	})
	t.Run("stage with two keys", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match":{}, "$limit":1}]`)
		assert.ErrorContains(t, err, "exactly one key")
	})
	t.Run("unknown stage", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$bucket":{}}]`)
		assert.ErrorContains(t, err, "unknown stage")
	})
	t.Run("stage error includes index", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$limit":1},{"$skip":-1}]`)
		assert.ErrorContains(t, err, "(at 1.$skip)")
	})
	t.Run("full pipeline", func(t *testing.T) {
		p, err := ParsePipeline(`[
			{"$match": {"a": {"$gt": 1}}},
			{"$sort": {"a": 1, "b": -1}},
			{"$skip": 5},
			{"$limit": 10},
			{"$unwind": "$tags"},
			{"$group": {"_id": "$tags", "total": {"$sum": "$n"}}},
			{"$project": {"total": 1}},
			{"$addFields": {"x": "$total"}},
			{"$count": "n"}
		]`)
		require.NoError(t, err)
		require.Len(t, p, 9)
		assert.IsType(t, MatchSpec{}, p[0])
		assert.IsType(t, SortSpec{}, p[1])
		assert.IsType(t, SkipSpec{}, p[2])
		assert.IsType(t, LimitSpec{}, p[3])
		assert.IsType(t, UnwindSpec{}, p[4])
		assert.IsType(t, GroupSpec{}, p[5])
		assert.IsType(t, ProjectSpec{}, p[6])
		assert.IsType(t, AddFieldsSpec{}, p[7])
		assert.IsType(t, CountSpec{}, p[8])
	})
	t.Run("pipeline passthrough", func(t *testing.T) {
		p := Pipeline{LimitSpec{N: 1}}
		p2, err := ParsePipeline(p)
		require.NoError(t, err)
		assert.Equal(t, p, p2)
	})
}

func TestParseMatchExpr(t *testing.T) {
	t.Run("pure expr", func(t *testing.T) {
		p := MustParsePipeline(`[{"$match": {"$expr": {"$gt": ["$a", "$b"]}}}]`)
		s := p[0].(MatchSpec)
		assert.Nil(t, s.Filter)
		require.Len(t, s.Exprs, 1)
		assert.Equal(t, `$match {"$expr":{$gt:[$a,$b]}}`, s.String())
	})
	t.Run("mixed spec splits", func(t *testing.T) {
		p := MustParsePipeline(`[{"$match": {"a": 1, "$expr": {"$gt": ["$x", "$y"]}}}]`)
		s := p[0].(MatchSpec)
		require.NotNil(t, s.Filter)
		require.Len(t, s.Exprs, 1)
		assert.Contains(t, s.String(), `"a"`)
		assert.Contains(t, s.String(), `{"$expr":{$gt:[$x,$y]}}`)
		assert.Contains(t, s.String(), `"$and"`)
	})
	t.Run("nested in top-level $and", func(t *testing.T) {
		p := MustParsePipeline(`[{"$match": {"$and": [
			{"a": 1},
			{"$expr": {"$gt": ["$x", "$y"]}},
			{"b": 2, "$expr": {"$eq": ["$p", "$q"]}}
		]}}]`)
		s := p[0].(MatchSpec)
		require.NotNil(t, s.Filter)
		require.Len(t, s.Exprs, 2)
		assert.Equal(t, `{$gt:[$x,$y]}`, s.Exprs[0].String())
		assert.Equal(t, `{$eq:[$p,$q]}`, s.Exprs[1].String())
		fs := s.Filter.String()
		assert.Contains(t, fs, `"a"`)
		assert.Contains(t, fs, `"b"`)
	})
	t.Run("$and of only exprs leaves no filter", func(t *testing.T) {
		p := MustParsePipeline(`[{"$match": {"$and": [
			{"$expr": {"$gt": ["$x", 1]}},
			{"$expr": {"$lt": ["$x", 9]}}
		]}}]`)
		s := p[0].(MatchSpec)
		assert.Nil(t, s.Filter)
		assert.Len(t, s.Exprs, 2)
	})
	t.Run("rejected under $or and $nor", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match": {"$or": [{"a": 1}, {"$expr": {"$gt": ["$x", "$y"]}}]}}]`)
		assert.ErrorContains(t, err, "$expr is not supported under $or")
		assert.ErrorContains(t, err, "(at 0.$match.$or)")
		_, err = ParsePipeline(`[{"$match": {"$nor": [{"$expr": true}]}}]`)
		assert.ErrorContains(t, err, "$expr is not supported under $nor")
		// Nested one level down inside $and still reports the $or placement.
		_, err = ParsePipeline(`[{"$match": {"$and": [{"$or": [{"$expr": true}]}]}}]`)
		assert.ErrorContains(t, err, "$expr is not supported under $or")
		assert.ErrorContains(t, err, "(at 0.$match.$and.0.$or)")
	})
	t.Run("field-level $expr stays a filter error", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match": {"a": {"$expr": 1}}}]`)
		assert.ErrorContains(t, err, "unknown operator: $expr")
		assert.ErrorIs(t, err, query.ErrUnknownOperator)
	})
	t.Run("$expr key deep inside an equality value is data", func(t *testing.T) {
		p := MustParsePipeline(`[{"$match": {"a": {"b": {"$expr": 1}}}}]`)
		s := p[0].(MatchSpec)
		assert.NotNil(t, s.Filter)
		assert.Empty(t, s.Exprs)
	})
	t.Run("expression parse error located", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match": {"$expr": {"$bogus": 1}}}]`)
		assert.ErrorContains(t, err, "unsupported expression operator: $bogus")
		assert.ErrorContains(t, err, "(at 0.$match.$expr.$bogus)")
		assert.ErrorIs(t, err, query.ErrUnknownOperator)
	})
	t.Run("stripped filter error still structured", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match": {"$expr": true, "a": {"$sizee": 1}}}]`)
		assert.ErrorContains(t, err, "unknown operator: $sizee")
		assert.ErrorIs(t, err, query.ErrUnknownOperator)
	})
	t.Run("filter error keeps original $and indices", func(t *testing.T) {
		// The $expr-only element 0 is stripped out before the filter parse;
		// the error must still point at element 1 of the user's spec.
		_, err := ParsePipeline(`[{"$match": {"$and": [{"$expr": true}, {"b": {"$sizee": 1}}]}}]`)
		assert.ErrorContains(t, err, "unknown operator: $sizee")
		assert.ErrorContains(t, err, "(at 0.$match.$and.1.b.$sizee)")
	})
	t.Run("nested $and filter error keeps original indices", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$match": {"$and": [
			{"$expr": true},
			{"$and": [{"$expr": true}, {"c": {"$bogus": 1}}]}
		]}}]`)
		assert.ErrorContains(t, err, "unknown operator: $bogus")
		assert.ErrorContains(t, err, "(at 0.$match.$and.1.$and.1.c.$bogus)")
	})
}

func TestParseSortStage(t *testing.T) {
	t.Run("directions", func(t *testing.T) {
		p := MustParsePipeline(`[{"$sort": {"a.b": 1, "c": -1}}]`)
		s := p[0].(SortSpec)
		require.Len(t, s.Fields, 2)
		assert.Equal(t, []string{"a", "b"}, s.Fields[0].Path)
		assert.False(t, s.Fields[0].Reverse)
		assert.True(t, s.Fields[1].Reverse)
	})
	t.Run("invalid direction", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$sort": {"a": 2}}]`)
		assert.ErrorContains(t, err, "must be 1 or -1")
		_, err = ParsePipeline(`[{"$sort": {"a": "asc"}}]`)
		assert.ErrorContains(t, err, "must be 1 or -1")
	})
	t.Run("empty", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$sort": {}}]`)
		assert.ErrorContains(t, err, "at least one field")
	})
}

func TestParseSkipLimitCount(t *testing.T) {
	_, err := ParsePipeline(`[{"$skip": -1}]`)
	assert.ErrorContains(t, err, "non-negative")
	_, err = ParsePipeline(`[{"$limit": 0}]`)
	assert.ErrorContains(t, err, "positive")
	_, err = ParsePipeline(`[{"$count": ""}]`)
	assert.ErrorContains(t, err, "empty field name")
	_, err = ParsePipeline(`[{"$count": "$x"}]`)
	assert.ErrorContains(t, err, "must not start with $")
	_, err = ParsePipeline(`[{"$count": 5}]`)
	assert.ErrorContains(t, err, "must be a string")
}

func TestParseProject(t *testing.T) {
	t.Run("include and expression", func(t *testing.T) {
		p := MustParsePipeline(`[{"$project": {"a": 1, "b": true, "c": "$x.y", "d": "lit"}}]`)
		s := p[0].(ProjectSpec)
		require.Len(t, s.Fields, 4)
		assert.IsType(t, &FieldRefExpr{}, s.Fields[0].Expr)
		assert.Equal(t, []string{"a"}, s.Fields[0].Expr.(*FieldRefExpr).Path)
		assert.IsType(t, &FieldRefExpr{}, s.Fields[1].Expr)
		assert.Equal(t, []string{"x", "y"}, s.Fields[2].Expr.(*FieldRefExpr).Path)
		assert.IsType(t, &LiteralExpr{}, s.Fields[3].Expr)
	})
	t.Run("id can be projected", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$project": {"id": 1}}]`)
		assert.NoError(t, err)
	})
	t.Run("exclusion rejected", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$project": {"a": 0}}]`)
		assert.ErrorContains(t, err, "exclusion")
		_, err = ParsePipeline(`[{"$project": {"a": false}}]`)
		assert.ErrorContains(t, err, "exclusion")
	})
	t.Run("dotted output rejected", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$project": {"a.b": 1}}]`)
		assert.ErrorContains(t, err, "dotted")
	})
	t.Run("addFields literal numbers stay literal", func(t *testing.T) {
		p := MustParsePipeline(`[{"$addFields": {"a": 1}}]`)
		s := p[0].(AddFieldsSpec)
		assert.IsType(t, &LiteralExpr{}, s.Fields[0].Expr)
	})
	t.Run("set alias", func(t *testing.T) {
		p := MustParsePipeline(`[{"$set": {"a": 1}}]`)
		assert.IsType(t, AddFieldsSpec{}, p[0])
	})
}

func TestParseUnwind(t *testing.T) {
	t.Run("string form", func(t *testing.T) {
		p := MustParsePipeline(`[{"$unwind": "$a.b"}]`)
		s := p[0].(UnwindSpec)
		assert.Equal(t, []string{"a", "b"}, s.Path)
		assert.False(t, s.PreserveNullAndEmptyArrays)
	})
	t.Run("object form", func(t *testing.T) {
		p := MustParsePipeline(`[{"$unwind": {"path": "$a", "preserveNullAndEmptyArrays": true}}]`)
		s := p[0].(UnwindSpec)
		assert.Equal(t, []string{"a"}, s.Path)
		assert.True(t, s.PreserveNullAndEmptyArrays)
	})
	t.Run("errors", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$unwind": "a"}]`)
		assert.ErrorContains(t, err, "must start with $")
		_, err = ParsePipeline(`[{"$unwind": "$"}]`)
		assert.ErrorContains(t, err, "must start with $")
		_, err = ParsePipeline(`[{"$unwind": {"path": "$a", "bogus": 1}}]`)
		assert.ErrorContains(t, err, "unknown $unwind option")
		_, err = ParsePipeline(`[{"$unwind": 5}]`)
		assert.ErrorContains(t, err, "must be a string or an object")
	})
}

func TestParseGroup(t *testing.T) {
	t.Run("_id maps to key", func(t *testing.T) {
		p := MustParsePipeline(`[{"$group": {"_id": "$cat", "n": {"$count": {}}, "s": {"$sum": "$v"}}}]`)
		s := p[0].(GroupSpec)
		assert.IsType(t, &FieldRefExpr{}, s.Key)
		require.Len(t, s.Accums, 2)
		assert.Equal(t, AccumCount, s.Accums[0].Op)
		assert.Nil(t, s.Accums[0].Arg)
		assert.Equal(t, AccumSum, s.Accums[1].Op)
		assert.NotNil(t, s.Accums[1].Arg)
	})
	t.Run("id spelling accepted", func(t *testing.T) {
		p := MustParsePipeline(`[{"$group": {"id": null}}]`)
		s := p[0].(GroupSpec)
		assert.IsType(t, &LiteralExpr{}, s.Key)
	})
	t.Run("compound key", func(t *testing.T) {
		p := MustParsePipeline(`[{"$group": {"_id": {"a": "$x", "b": "$y"}}}]`)
		s := p[0].(GroupSpec)
		assert.IsType(t, &ObjectExpr{}, s.Key)
	})
	t.Run("both id spellings rejected", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$group": {"_id": "$a", "id": "$b"}}]`)
		assert.ErrorContains(t, err, "both id and _id")
	})
	t.Run("missing key", func(t *testing.T) {
		_, err := ParsePipeline(`[{"$group": {"n": {"$sum": 1}}}]`)
		assert.ErrorContains(t, err, "requires an id")
	})
	t.Run("all accumulators", func(t *testing.T) {
		p := MustParsePipeline(`[{"$group": {"_id": null,
			"a": {"$sum": "$v"}, "b": {"$avg": "$v"}, "c": {"$min": "$v"},
			"d": {"$max": "$v"}, "e": {"$count": {}}, "f": {"$first": "$v"},
			"g": {"$last": "$v"}, "h": {"$push": "$v"}, "i": {"$addToSet": "$v"}}}]`)
		s := p[0].(GroupSpec)
		require.Len(t, s.Accums, 9)
		ops := make([]AccumOp, 0, 9)
		for _, a := range s.Accums {
			ops = append(ops, a.Op)
		}
		assert.Equal(t, []AccumOp{AccumSum, AccumAvg, AccumMin, AccumMax, AccumCount,
			AccumFirst, AccumLast, AccumPush, AccumAddToSet}, ops)
	})
