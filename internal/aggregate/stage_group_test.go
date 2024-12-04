package aggregate

import (
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runGroup runs the pipeline and returns emitted rows sorted by their JSON
// encoding (group emit order is unspecified — first-seen — so tests sort).
func runGroup(t *testing.T, src Stage, pipeline string, limits Limits) []string {
	t.Helper()
	got := runPipeline(t, src, pipeline, limits)
	sort.Strings(got)
	return got
}

func sortedJsonRows(t *testing.T, jsons ...string) []string {
	t.Helper()
	rows := jsonRows(t, jsons...)
	sort.Strings(rows)
	return rows
}

func TestGroupStage(t *testing.T) {
	t.Run("sum avg count by key", func(t *testing.T) {
		src := newSliceSource(
			`{"id":1,"cat":"a","v":1}`,
			`{"id":2,"cat":"b","v":10}`,
			`{"id":3,"cat":"a","v":2}`,
			`{"id":4,"cat":"b","v":20}`,
			`{"id":5,"cat":"a","v":3}`,
		)
		got := runGroup(t, src, `[{"$group": {"_id": "$cat",
			"total": {"$sum": "$v"}, "avg": {"$avg": "$v"}, "n": {"$count": {}}}}]`, Limits{})
		assert.Equal(t, sortedJsonRows(t,
			`{"id":"a","total":6,"avg":2,"n":3}`,
			`{"id":"b","total":30,"avg":15,"n":2}`,
		), got)
	})

	t.Run("missing key groups as null", func(t *testing.T) {
		src := newSliceSource(
			`{"id":1,"v":1}`,
			`{"id":2,"cat":null,"v":2}`,
			`{"id":3,"cat":"x","v":4}`,
		)
		got := runGroup(t, src, `[{"$group": {"_id": "$cat", "n": {"$count": {}}}}]`, Limits{})
		assert.Equal(t, sortedJsonRows(t,
			`{"id":null,"n":2}`,
			`{"id":"x","n":1}`,
		), got)
	})

	t.Run("traversed path key", func(t *testing.T) {
		// Implicit array traversal: the collected array is the group key
		// (compared marshaled, so equal collections group together).
		src := newSliceSource(
			`{"id":1,"a":[{"b":1},{"b":2}]}`,
			`{"id":2,"a":[{"b":1},{"x":0},{"b":2}]}`,
			`{"id":3,"a":[{"b":9}]}`,
			`{"id":4,"a":[]}`,
		)
		got := runGroup(t, src, `[{"$group": {"_id": "$a.b", "n": {"$count": {}}}}]`, Limits{})
		assert.Equal(t, sortedJsonRows(t,
			`{"id":[1,2],"n":2}`,
			`{"id":[9],"n":1}`,
			`{"id":[],"n":1}`,
		), got)
	})
