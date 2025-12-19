package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestKnnParse pins the $knn grammar: exactly one accepted form, and a
// normative error string for every rejected shape. The error strings are part
// of the contract — programmatic consumers see the same rules re-checked at
// detection, and both layers must speak identically.
func TestKnnParse(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			json string
			want Knn
		}{
			{
				name: "plain array query",
				json: `{"v":{"$knn":{"$query":[0.5,1,2],"$k":10}}}`,
				want: Knn{Query: []float32{0.5, 1, 2}, K: 10},
			},
			{
				name: "packed $vector query",
				json: `{"v":{"$knn":{"$query":{"$vector":[0.5,1,2]},"$k":10}}}`,
				want: Knn{Query: []float32{0.5, 1, 2}, K: 10},
			},
			{
				name: "all options",
				json: `{"v":{"$knn":{"$query":[1],"$k":5,"$ef":400,"$index":"emb"}}}`,
				want: Knn{Query: []float32{1}, K: 5, Ef: 400, Index: "emb"},
			},
			{
				name: "ef == k",
				json: `{"v":{"$knn":{"$query":[1],"$k":7,"$ef":7}}}`,
				want: Knn{Query: []float32{1}, K: 7, Ef: 7},
			},
			{
				name: "dotted path",
				json: `{"a.b":{"$knn":{"$query":[1],"$k":1}}}`,
				want: Knn{Query: []float32{1}, K: 1},
			},
			{
				name: "under $and",
				json: `{"$and":[{"v":{"$knn":{"$query":[1],"$k":3}}},{"x":1}]}`,
				want: Knn{Query: []float32{1}, K: 3},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, err := ParseCondition(tc.json)
				require.NoError(t, err)
				require.True(t, ContainsKnn(f), "parsed filter must contain the Knn")
				var got *Knn
				var walk func(Filter)
				walk = func(f Filter) {
					switch ft := f.(type) {
					case Knn:
						got = &ft
					case Key:
						walk(ft.Filter)
					case And:
						for _, s := range ft {
							walk(s)
						}
					case *And:
						for _, s := range *ft {
							walk(s)
						}
					}
				}
				walk(f)
				require.NotNil(t, got)
				assert.Equal(t, tc.want, *got)
			})
		}
	})

	t.Run("rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			json    string
			wantErr string
		}{
			{
				name:    "not an object: bare array",
				json:    `{"v":{"$knn":[1,2,3]}}`,
				wantErr: `$knn must be an object, e.g. {"$knn":{"$query":[...],"$k":10}}`,
			},
			{
				name: "not an object: sole-key $vector (eaten by extjson into a vector VALUE)",
				json: `{"v":{"$knn":{"$vector":[1,2]}}}`,
				// anyenc decodes the single-key {"$vector":[…]} object into a
				// TypeVectorF32 value before the parser sees it, so this fails
				// the object check — not the unknown-field check.
				wantErr: `$knn must be an object`,
			},
			{
				name:    "missing $query",
				json:    `{"v":{"$knn":{"$k":10}}}`,
				wantErr: `$knn requires $query`,
			},
			{
				name:    "$query not numeric",
