package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// Dotted paths through arrays of objects: MongoDB matcher semantics
// (docs/query-filter-contract.md item 14).
func TestKey_PathThroughArrays(t *testing.T) {
	cases := []struct {
		filter string
		doc    string
		want   bool
	}{
		{`{"a.b":1}`, `{"a":[{"b":1},{"b":2}]}`, true},
		{`{"a.b":3}`, `{"a":[{"b":1},{"b":2}]}`, false},
		{`{"a.b":1}`, `{"a":[{"b":[1,2]}]}`, true},          // leaf array, per element
		{`{"a.b":[1,2]}`, `{"a":[{"b":[1,2]}]}`, true},      // leaf array, whole
		{`{"a.b":[1,2]}`, `{"a":[{"b":1},{"b":2}]}`, false}, // not a collected array
		{`{"a.b":1}`, `{"a":[[{"b":1}]]}`, false},           // nested arrays are not traversed
		{`{"a.b.c":1}`, `{"a":[{"b":[{"c":1}]}]}`, true},    // traversal repeats per level
		// independent quantification per operator
		{`{"a.b":{"$gt":1,"$lt":2}}`, `{"a":[{"b":1},{"b":2}]}`, true},
		{`{"a.b":{"$gt":1,"$lte":1}}`, `{"a":[{"b":1},{"b":2}]}`, true},
		{`{"a.b":{"$in":[1],"$nin":[2]}}`, `{"a":[{"b":1},{"b":2}]}`, false},
		{`{"a.b":{"$in":[1],"$nin":[2]}}`, `{"a":[{"b":1},{"b":3}]}`, true},
		{`{"a.b":{"$all":[1,2]}}`, `{"a":[{"b":1},{"b":2}]}`, true},
		// negations: no leaf may match
		{`{"a.b":{"$ne":1}}`, `{"a":[{"b":1},{"b":2}]}`, false},
		{`{"a.b":{"$ne":3}}`, `{"a":[{"b":1},{"b":2}]}`, true},
		{`{"a.b":{"$nin":[2,3]}}`, `{"a":[{"b":1},{"b":2}]}`, false},
		{`{"a.b":{"$not":{"$gt":1}}}`, `{"a":[{"b":1},{"b":2}]}`, false},
		{`{"a.b":{"$not":{"$gt":5}}}`, `{"a":[{"b":1},{"b":2}]}`, true},
		{`{"$nor":[{"a.b":1}]}`, `{"a":[{"b":1},{"b":2}]}`, false},
