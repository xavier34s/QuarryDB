package test

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Limit/Offset window on a write verb must select the documents in the
// query's sort order — the exact set the equivalent Iter yields — not in
// whatever order the chosen plan happens to scan.

func writeOrderColl(t *testing.T, n int) quarrydb.Collection {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "write_order")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, quarrydb.IndexInfo{Name: "seq", Fields: []string{"seq"}}))
	// seq is a shuffled permutation of 1..n (i*7 mod 11, n=10) so that NEITHER
	// sort direction coincides with any plan's natural scan order (pk or
	// insertion) — every case below is order-sensitive.
	require.Equal(t, 10, n, "seq permutation below assumes n=10")
	for i := 1; i <= n; i++ {
		require.NoError(t, coll.Insert(ctx,
			anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"seq":%d,"n":0}`, i, i*7%11))))
	}
	return coll
}

func writeOrderIterIds(t *testing.T, q quarrydb.Query) []int {
	it, err := q.Iter(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, it.Close()) }()
	var ids []int
	for it.Next() {
		doc, err := it.Doc()
		require.NoError(t, err)
		ids = append(ids, doc.Value().GetInt("id"))
	}
	require.NoError(t, it.Err())
	return ids
}

func writeOrderSurvivors(t *testing.T, coll quarrydb.Collection) map[int]struct{} {
	ids := map[int]struct{}{}
	for _, id := range writeOrderIterIds(t, coll.Find(nil)) {
		ids[id] = struct{}{}
	}
	return ids
}

func TestCollQuery_SortLimitDelete_RemovesSameDocsAsIter(t *testing.T) {
	// Retention shape: "delete the 3 oldest". The docs Iter selects under the
	// same sort+limit are the only ones Delete may remove.
	coll := writeOrderColl(t, 10)

	wantGone := writeOrderIterIds(t, coll.Find(nil).Sort("seq").Limit(3))
	require.Equal(t, []int{8, 5, 2}, wantGone)

	res, err := coll.Find(nil).Sort("seq").Limit(3).Delete(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, res.Modified)

	survivors := writeOrderSurvivors(t, coll)
	for _, id := range wantGone {
		assert.NotContains(t, survivors, id, "doc %d should have been deleted", id)
	}
	assert.Len(t, survivors, 7)
}

func TestCollQuery_SortDescLimitDelete_RemovesNewest(t *testing.T) {
	coll := writeOrderColl(t, 10)

	res, err := coll.Find(nil).Sort("-seq").Limit(2).Delete(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, res.Modified)

	// -seq: highest seq values are 10 (id 3) and 9 (id 6).
	survivors := writeOrderSurvivors(t, coll)
	assert.NotContains(t, survivors, 3)
	assert.NotContains(t, survivors, 6)
	assert.Contains(t, survivors, 8)
}

func TestCollQuery_SortLimitUpdate_ModifiesSameDocsAsIter(t *testing.T) {
	coll := writeOrderColl(t, 10)

	wantTouched := writeOrderIterIds(t, coll.Find(nil).Sort("-seq").Limit(3))
	require.Equal(t, []int{3, 6, 9}, wantTouched)

	res, err := coll.Find(nil).Sort("-seq").Limit(3).Update(ctx, anyenc.MustParseJson(`{"$inc":{"n":1}}`))
	require.NoError(t, err)
	assert.Equal(t, 3, res.Modified)

	touched := writeOrderIterIds(t, coll.Find(`{"n":1}`))
	assert.ElementsMatch(t, wantTouched, touched)
}

func TestCollQuery_SortOffsetDelete_SkipsSameDocsAsIter(t *testing.T) {
	coll := writeOrderColl(t, 10)

	wantGone := writeOrderIterIds(t, coll.Find(nil).Sort("seq").Offset(7))
	require.Equal(t, []int{9, 6, 3}, wantGone)

	res, err := coll.Find(nil).Sort("seq").Offset(7).Delete(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, res.Modified)

	survivors := writeOrderSurvivors(t, coll)
	for _, id := range wantGone {
		assert.NotContains(t, survivors, id)
	}
	assert.Len(t, survivors, 7)
}

func TestCollQuery_UnsortedLimitWrite_CardinalityOnly(t *testing.T) {
	// Guard against over-reach: with no sort, a bounded write promises only
	// HOW MANY documents it touches, not which ones.
	coll := writeOrderColl(t, 10)

	res, err := coll.Find(nil).Limit(4).Delete(ctx)
	require.NoError(t, err)
	assert.Equal(t, 4, res.Modified)
	assert.Len(t, writeOrderSurvivors(t, coll), 6)
}

func TestUnboundedSortedWrite_TouchesFullMatchedSet(t *testing.T) {
	// With no Limit/Offset the selected set is order-invariant, so the write
	// plans WITHOUT the sorter (no materialize-and-sort inside the write tx)
	// and must still touch every matching document exactly once.
	coll := writeOrderColl(t, 10)

	res, err := coll.Find(`{"seq":{"$gte":4}}`).Sort("-seq").
		Update(ctx, anyenc.MustParseJson(`{"$inc":{"n":1}}`))
	require.NoError(t, err)
	assert.Equal(t, 7, res.Modified, "seq 4..10 = 7 docs")

	touched := writeOrderIterIds(t, coll.Find(`{"n":1}`))
	assert.Len(t, touched, 7)

	res, err = coll.Find(nil).Sort("seq").Delete(ctx)
	require.NoError(t, err)
	assert.Equal(t, 10, res.Modified)
	assert.Empty(t, writeOrderSurvivors(t, coll))
}

// Compound-tuple bounds can overlap in key space even when the per-field
// bounds are disjoint: anyenc strings are not prefix-free across the NUL
// escape, so with two selected values in one escape family ("u1" and
// "u1\x00z") and an OPEN range on the NEXT index field, the 0xff pad after
// the shorter tuple covers keys the longer tuple's own range also selects.
// IndexIter then emits the shared entries twice: duplicate rows on Iter,
// a double-applied modifier on Update, and ErrDocNotFound (rolling back the
// whole batch) on Delete.

func compoundBoundsColl(t *testing.T, unique bool) quarrydb.Collection {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "compound_bounds")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, quarrydb.IndexInfo{Name: "ub", Fields: []string{"u", "b"}, Unique: unique}))
	docs := []string{
		`{"id":1,"u":"u1","b":1,"n":0}`,
		`{"id":2,"u":"u1\u0000z","b":2,"n":0}`,
		`{"id":3,"u":"u1\u0000z","b":3,"n":0}`,
		`{"id":4,"u":"u2","b":4,"n":0}`,
	}
	for _, d := range docs {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(d)))
	}
	return coll
}

const compoundBoundsFilter = `{"u":{"$in":["u1","u1\u0000z"]},"b":{"$gt":-1}}`

var compoundBoundsHint = quarrydb.IndexHint{IndexName: "ub", Boost: 1_000_000}

func requireCompoundIndexPlan(t *testing.T, q quarrydb.Query) {
	t.Helper()
	ex, err := q.Explain(ctx)
	require.NoError(t, err)
	require.Contains(t, ex.Sql, "ub", "test premise: the compound index must drive the plan\nplan: %s", ex.Sql)
	require.NotContains(t, ex.Sql, "FullScan", "test premise: not a FullScan\nplan: %s", ex.Sql)
}

func TestCompoundBounds_NulFamilyOpenRange_NoDuplicateRows(t *testing.T) {
	coll := compoundBoundsColl(t, false)
	q := coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint)
	requireCompoundIndexPlan(t, q)

	ids := writeOrderIterIds(t, coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint))
	assert.ElementsMatch(t, []int{1, 2, 3}, ids, "each matching doc exactly once")

	count, err := coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

func TestCompoundBounds_NulFamilyOpenRange_UpdateAppliesOnce(t *testing.T) {
	coll := compoundBoundsColl(t, false)
	res, err := coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint).
		Update(ctx, anyenc.MustParseJson(`{"$inc":{"n":1}}`))
	require.NoError(t, err)
	assert.Equal(t, 3, res.Modified)

	for _, id := range []int{1, 2, 3} {
		doc, err := coll.FindId(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, 1, doc.Value().GetInt("n"), "doc %d: $inc must apply exactly once", id)
	}
}

func TestCompoundBounds_NulFamilyOpenRange_DeleteSucceeds(t *testing.T) {
	coll := compoundBoundsColl(t, false)
	res, err := coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint).Delete(ctx)
	require.NoError(t, err, "a duplicate id in the delete set fails the second DeleteId and rolls back the batch")
	assert.Equal(t, 3, res.Modified)
	assert.Equal(t, map[int]struct{}{4: {}}, writeOrderSurvivors(t, coll))
}

func TestCompoundBounds_UniqueCompoundOverlap(t *testing.T) {
	coll := compoundBoundsColl(t, true)
	q := coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint)
	requireCompoundIndexPlan(t, q)

	ids := writeOrderIterIds(t, coll.Find(compoundBoundsFilter).IndexHint(compoundBoundsHint))
	assert.ElementsMatch(t, []int{1, 2, 3}, ids)
}

