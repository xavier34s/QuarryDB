package quarrydb

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/aggregate"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// collRows returns every document of coll ordered by id, as JSON strings.
func collRows(t *testing.T, coll Collection) []string {
	t.Helper()
	iter, err := coll.Find(nil).Sort("id").Iter(ctx)
	require.NoError(t, err)
	var res []string
	for iter.Next() {
		d, derr := iter.Doc()
		require.NoError(t, derr)
		res = append(res, d.Value().String())
	}
	require.NoError(t, iter.Err())
	require.NoError(t, iter.Close())
	return res
}

func TestCollection_AggregateOut(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "src")
	require.NoError(t, err)
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"cat":"a","v":10}`),
		anyenc.MustParseJson(`{"id":2,"cat":"b","v":20}`),
		anyenc.MustParseJson(`{"id":3,"cat":"a","v":30}`),
	))
	groupOut := func(target string) string {
		return fmt.Sprintf(`[
			{"$group": {"_id": "$cat", "total": {"$sum": "$v"}}},
			{"$sort": {"id": 1}},
			{"$out": %q}
		]`, target)
	}

	t.Run("into new collection", func(t *testing.T) {
		iter, err := coll.Aggregate(groupOut("out_new")).Iter(ctx)
		require.NoError(t, err)
		// Empty cursor: the write already executed inside Iter.
		assert.False(t, iter.Next())
		require.NoError(t, iter.Err())
		require.NoError(t, iter.Close())

		target, err := fx.OpenCollection(ctx, "out_new")
		require.NoError(t, err)
		assert.Equal(t, expectJson(t,
			`{"id":"a","total":40}`,
			`{"id":"b","total":20}`,
		), collRows(t, target))
	})

	t.Run("count returns docs written", func(t *testing.T) {
		n, err := coll.Aggregate(groupOut("out_count")).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
	})

	t.Run("close without next is a no-op after the eager write", func(t *testing.T) {
		iter, err := coll.Aggregate(groupOut("out_eager")).Iter(ctx)
		require.NoError(t, err)
		// Written before Close: Iter itself executed the pipeline.
		target, err := fx.OpenCollection(ctx, "out_eager")
		require.NoError(t, err)
		assertCollCount(t, target, 2)
		require.NoError(t, iter.Close())
		assertCollCount(t, target, 2)
		assert.ErrorIs(t, iter.Close(), ErrIterClosed)
	})

	t.Run("into existing replaces contents, indexes preserved and rebuilt", func(t *testing.T) {
		target, err := fx.CreateCollection(ctx, "out_existing")
		require.NoError(t, err)
		require.NoError(t, target.EnsureIndex(ctx, IndexInfo{Fields: []string{"total"}}))
		require.NoError(t, target.Insert(ctx,
			anyenc.MustParseJson(`{"id":"old1","total":999}`),
			anyenc.MustParseJson(`{"id":"old2","total":998}`),
		))

		n, err := coll.Aggregate(groupOut("out_existing")).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, 2, n)
		assert.Equal(t, expectJson(t,
			`{"id":"a","total":40}`,
			`{"id":"b","total":20}`,
		), collRows(t, target))

		// The declared index survived and serves the new contents.
		require.Len(t, target.GetIndexes(), 1)
		q := target.Find(`{"total": {"$gt": 30}}`).Sort("-total")
		explain, err := q.Explain(ctx)
		require.NoError(t, err)
		var used bool
		for _, ie := range explain.Indexes {
			if ie.Used && ie.Name == "total" {
				used = true
			}
		}
		assert.True(t, used, "filter on the materialized field must use the index:\n%s", explain.Plan)
		count, err := q.Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, count)
	})

	t.Run("swap is invisible to a reader on the old snapshot", func(t *testing.T) {
		target, err := fx.CreateCollection(ctx, "out_snapshot")
		require.NoError(t, err)
		require.NoError(t, target.Insert(ctx, anyenc.MustParseJson(`{"id":"old"}`)))

		rtx, err := fx.ReadTx(ctx)
		require.NoError(t, err)
		_, err = coll.Aggregate(groupOut("out_snapshot")).Count(ctx)
		require.NoError(t, err)
		// The reader's snapshot predates the swap: old contents, atomically.
		assertCollCountInTx(rtx.Context(), t, target, 1)
		require.NoError(t, rtx.Commit())
		assertCollCount(t, target, 2)
	})

	t.Run("empty result creates an empty collection", func(t *testing.T) {
		_, err := coll.Aggregate(`[{"$match": {"cat": "nope"}}, {"$out": "out_empty_new"}]`).Count(ctx)
		require.NoError(t, err)
		target, err := fx.OpenCollection(ctx, "out_empty_new")
		require.NoError(t, err)
		assertCollCount(t, target, 0)
	})

	t.Run("empty result empties an existing collection", func(t *testing.T) {
		target, err := fx.CreateCollection(ctx, "out_empty_existing")
		require.NoError(t, err)
		require.NoError(t, target.Insert(ctx, anyenc.MustParseJson(`{"id":"old"}`)))
		n, err := coll.Aggregate(`[{"$match": {"cat": "nope"}}, {"$out": "out_empty_existing"}]`).Count(ctx)
		require.NoError(t, err)
		assert.Equal(t, 0, n)
		assertCollCount(t, target, 0)
	})

	t.Run("duplicate result ids abort, nothing persisted", func(t *testing.T) {
		target, err := fx.CreateCollection(ctx, "out_dup")
		require.NoError(t, err)
		require.NoError(t, target.Insert(ctx, anyenc.MustParseJson(`{"id":"old"}`)))
		_, err = coll.Aggregate(`[
			{"$project": {"id": {"$literal": "same"}}},
			{"$out": "out_dup"}
		]`).Count(ctx)
		require.ErrorIs(t, err, ErrDocExists)
		// The whole write rolled back: the old contents survive.
		assert.Equal(t, expectJson(t, `{"id":"old"}`), collRows(t, target))
	})
