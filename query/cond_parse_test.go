package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fastjson"
)

type parserCase struct {
	query  string
	expect string
}

var validParserCases = []parserCase{
	{
		`{"a":1}`,
		`{"a": {"$eq": 1}}`,
	},
	{
		`{"a":1, "b":2}`,
		`{"$and":[{"a": {"$eq": 1}}, {"b": {"$eq": 2}}]}`,
	},
	{
		`{"$and":[{"a":1},{"b":2}]}`,
		`{"$and":[{"a": {"$eq": 1}}, {"b": {"$eq": 2}}]}`,
	},
	{
		`{"$or":[{"a":1},{"b":2}]}`,
		`{"$or":[{"a": {"$eq": 1}}, {"b": {"$eq": 2}}]}`,
	},
	{
		`{"$nor":[{"a":1},{"b":2}]}`,
		`{"$nor":[{"a": {"$eq": 1}}, {"b": {"$eq": 2}}]}`,
	},
	{
		`{"$or":[{"a":1},{"b":2}], "$and":[{"c":1}]}`,
		`{"$and":[{"$or":[{"a": {"$eq": 1}}, {"b": {"$eq": 2}}]}, {"c": {"$eq": 1}}]}`,
	},
	{
		`{"a": {"$lt":10, "$gt": 1}}`,
		`{"a": {"$and":[{"$lt": 10}, {"$gt": 1}]}}`,
	},
	{
		`{"a": {"$lte":10, "$gte": 1}}`,
		`{"a": {"$and":[{"$lte": 10}, {"$gte": 1}]}}`,
	},
	{
		`{"a": {"$ne": 1}}`,
		`{"a": {"$ne": 1}}`,
	},
	{
		`{"a": {"$eq": 1}}`,
		`{"a": {"$eq": 1}}`,
	},
	{
		`{"a": {"$in":[1]}}`,
		`{"a": {"$in":[1]}}`,
	},
	{
		`{"a": {"$in": [1], "$nin": [3,4], "$all": [5,6]}}`,
		`{"a": {"$and":[{"$in":[1]}, {"$nor":[{"$eq": 3}, {"$eq": 4}]}, {"$and":[{"$eq": 5}, {"$eq": 6}]}]}}`,
	},
	{
		`{"a":{"b":"c"}}`,
		`{"a": {"$eq": {"b":"c"}}}`,
	},
	{
		`{"a":[1,2,3]}`,
		`{"a": {"$eq": [1,2,3]}}`,
	},
	{
