package aggregate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestFacetStage(t *testing.T) {
	rows := []string{
		`{"id":1,"cat":"a","v":10,"tags":["x","y"]}`,
		`{"id":2,"cat":"b","v":20,"tags":["x"]}`,
		`{"id":3,"cat":"a","v":30,"tags":[]}`,
		`{"id":4,"cat":"b","v":40}`,
	}
	t.Run("dashboard fan-out", func(t *testing.T) {
		got := runPipeline(t, newSliceSource(rows...), `[{"$facet": {
			"count": [{"$count": "n"}],
			"sums": [{"$group": {"_id": "$cat", "total": {"$sum": "$v"}}}],
			"top2": [{"$sort": {"v": -1}}, {"$limit": 2}, {"$project": {"v": 1}}],
			"big": [{"$match": {"v": {"$gte": 30}}}, {"$count": "n"}]
		}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{
			"count": [{"n":4}],
			"sums": [{"id":"a","total":40},{"id":"b","total":60}],
			"top2": [{"v":40},{"v":30}],
			"big": [{"n":2}]
		}`), got)
	})
	t.Run("empty input", func(t *testing.T) {
		got := runPipeline(t, newSliceSource(), `[{"$facet": {
			"count": [{"$count": "n"}],
			"docs": [{"$match": {}}]
		}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"count": [{"n":0}], "docs": []}`), got)
	})
	t.Run("stages after facet", func(t *testing.T) {
		got := runPipeline(t, newSliceSource(rows...), `[
			{"$facet": {"count": [{"$count": "n"}], "top": [{"$sort": {"v": -1}}, {"$limit": 1}]}},
			{"$unwind": "$count"},
			{"$unwind": "$top"},
			{"$project": {"best": "$top.v", "n": "$count.n"}}
		]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"best":40,"n":4}`), got)
	})
	t.Run("mutating facet does not leak into siblings", func(t *testing.T) {
		// "mut" overlays/unwinds its (private) rows; "raw", driven after it
		// each round, must see the pristine shared documents.
		got := runPipeline(t, newSliceSource(rows...), `[{"$facet": {
			"mut": [{"$addFields": {"z": 1}}, {"$unwind": "$tags"}, {"$count": "n"}],
			"raw": [{"$project": {"id": 1, "tags": 1}}]
		}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{
			"mut": [{"n":3}],
			"raw": [{"id":1,"tags":["x","y"]},{"id":2,"tags":["x"]},{"id":3,"tags":[]},{"id":4}]
		}`), got)
	})
	t.Run("abandoned undo stays facet-local", func(t *testing.T) {
		// $limit finishes "mut" before $addFields' overlay of row 1 is undone;
		// the pollution must stay in mut's private row copy.
		got := runPipeline(t, newSliceSource(rows...), `[{"$facet": {
			"mut": [{"$addFields": {"z": 1}}, {"$limit": 1}],
			"raw": [{"$project": {"id": 1, "z": {"$ifNull": ["$z", "none"]}}}]
		}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{
			"mut": [{"id":1,"cat":"a","v":10,"tags":["x","y"],"z":1}],
			"raw": [{"id":1,"z":"none"},{"id":2,"z":"none"},{"id":3,"z":"none"},{"id":4,"z":"none"}]
		}`), got)
