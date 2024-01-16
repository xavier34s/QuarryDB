package quarrydb

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// fixedCountTx stands in for the read tx in docCount tests: it reports how
// often the fallback namespace walk ran.
type fixedCountTx struct {
	count int
	calls *int
}

func (f fixedCountTx) Count(ns *btree.Namespace) (int, error) {
	*f.calls++
	return f.count, nil
}

// TestCollQuery_DocCountSkipsWalkWithoutIndexes guards the plan-path shortcut:
// with no secondary indexes the planner has a single candidate, so
// docCountForPlan must not pay the O(namespace pages) tx.Count walk before
// every query; docCountExact (Explain) always returns the real number.
func TestCollQuery_DocCountSkipsWalkWithoutIndexes(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "test")
	require.NoError(t, err)
	q := &collQuery{c: coll.(*collection)}
	idxs := q.c.loadIndexes()
	require.Empty(t, idxs)

	var calls int
	tx := fixedCountTx{count: 42, calls: &calls}

	assert.Equal(t, 0, q.docCountForPlan(tx, q.c.cur(), idxs))
	assert.Equal(t, 0, calls, "plan-path docCount must skip the namespace walk with no secondary indexes")

	assert.Equal(t, 42, q.docCountExact(tx, q.c.cur(), idxs), "explain-path docCount must stay exact")
	assert.Equal(t, 1, calls)
}

// TestCollQuery_InArrayMember_CountIterConsistent: an $in set containing an
// array (including the empty array) must produce the same result via the
// index/Count path and the filter/Iter path. In.Ok used to skip the
// whole-array membership probe that Comp.Ok performs, so Count (index bounds
// include whole-array keys) disagreed with Iter.
func TestCollQuery_InArrayMember_CountIterConsistent(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "test")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Fields: []string{"x"}}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"x":[]}`),
		anyenc.MustParseJson(`{"id":2,"x":1}`),
		anyenc.MustParseJson(`{"id":3,"x":[1,2]}`),
	))

	for filter, want := range map[string]int{
		`{"x":{"$in":[[],1]}}`:  3, // [] matches doc1 whole-array; 1 matches docs 2,3
		`{"x":{"$in":[[1,2]]}}`: 1, // whole-array member
		`{"x":{"$in":[[],5]}}`:  1, // empty array only
	} {
		cnt, err := coll.Find(filter).Count(ctx)
		require.NoError(t, err, filter)
		assert.Equal(t, want, cnt, "Count %s", filter)
		iterN := 0
		it, err := coll.Find(filter).Iter(ctx)
		require.NoError(t, err, filter)
		for it.Next() {
			iterN++
		}
		require.NoError(t, it.Close())
		assert.Equal(t, want, iterN, "Iter %s", filter)
	}
}

func TestCollQuery_Count(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "test")
	require.NoError(t, err)
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1, "a":1}`),
		anyenc.MustParseJson(`{"id":2, "a":2}`),
		anyenc.MustParseJson(`{"id":3, "a":3}`),
		anyenc.MustParseJson(`{"id":4, "a":4}`),
		anyenc.MustParseJson(`{"id":5, "a":5}`),
	))

	t.Run("no filter", func(t *testing.T) {
		assertQueryCount(t, coll.Find(nil), 5)
	})

	t.Run("filter", func(t *testing.T) {
		assertQueryCount(t, coll.Find(`{"a":{"$in":[2,3,4]}}`), 3)
	})

}

// TestQueryCount_AndConjunctionLostInCount is the end-to-end regression pin
// for the lost-conjunct class: an indexed CountOnly query whose same-field
// conjuncts are mutually
// exclusive must Count 0, matching Iter. Pre-fix, And.IndexBounds dropped the
// $gte conjunct and the CountOnly fast path (which skips FilterIter for an
// index that "covers" the filter) returned 2. The fix gates that fast path:
// And.IndexBounds over-approximates and indexCoversFilter rejects the
// 2-predicate field (unit gate: qplanner.TestIndexCoversFilter_GatesMultiPredicateField).
// This test pins the fix at the public Count API.
func TestQueryCount_AndConjunctionLostInCount(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "i04")
	require.NoError(t, err)
	// Index on "a" so the planner takes the indexed PointLookup CountOnly
	// fast path — the only path the bug lives on (Iter always re-filters).
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Fields: []string{"a"}}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"a":1}`),
		anyenc.MustParseJson(`{"id":2,"a":2}`),
		anyenc.MustParseJson(`{"id":3,"a":5}`),
		anyenc.MustParseJson(`{"id":4,"a":10}`),
	))

	// a ∈ {1,2} AND a >= 5 = ∅ for both the $and form and the equivalent
	// same-field inline form.
	for _, filter := range []string{
		`{"a":{"$in":[1,2]},"$and":[{"a":{"$gte":5}}]}`,
		`{"a":{"$in":[1,2],"$gte":5}}`,
	} {
		t.Run(filter, func(t *testing.T) {
			assertQueryCount(t, coll.Find(filter), 0)

			it, err := coll.Find(filter).Iter(ctx)
			require.NoError(t, err)
			n := 0
			for it.Next() {
				n++
			}
			require.NoError(t, it.Err())
			require.NoError(t, it.Close())
			assert.Equal(t, 0, n, "Iter must agree with Count")
		})
	}
}

// TestQueryCount_ArrayTwoSidedRange is the fail-before-fix gate for the
// array-range follow-up: a two-sided range ($gte AND $lte) over an
// ARRAY/multi-key field.
// Array filter semantics match each conjunct against the whole array
// independently, so a doc matches if SOME element is >=lo AND SOME (possibly
// different) element is <=hi. INTERSECTING the conjunct bounds (the original
// approach) narrows the seek to [lo,hi] and misses docs like [5,1,4] (5>=2,
// 1<=3, but no element in [2,3]) — under-counting Count AND Iter. The fix makes
// And.IndexBounds over-approximate (sound seek superset) and gates the CountOnly
// fast path so it is not taken when bounds don't exactly capture the filter.
func TestQueryCount_ArrayTwoSidedRange(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "arr_range")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "tags", Fields: []string{"tags"}}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"tags":[5,1,4]}`), // 5>=2 and 1<=3 → matches (no element IN [2,3])
		anyenc.MustParseJson(`{"id":2,"tags":[3]}`),     // 3>=2 and 3<=3 → matches
		anyenc.MustParseJson(`{"id":3,"tags":[2,9]}`),   // 2>=2 and 2<=3 → matches
		anyenc.MustParseJson(`{"id":4,"tags":[7]}`),     // 7>=2 but no element <=3 → no match
	))

	const filter = `{"tags":{"$gte":2,"$lte":3}}`
	// Force the index so the bug path (the narrowed seek) is exercised; with 4
	// docs the cost model would otherwise pick FullScan, which filters correctly.
	hint := IndexHint{IndexName: "tags", Boost: 1_000_000}

	explain, err := coll.Find(filter).IndexHint(hint).Explain(ctx)
	require.NoError(t, err)
	require.Contains(t, explain.Sql, "IndexScan", "reproducer must take the index path; got: %s", explain.Sql)
	// The index has seen arrays (multikey flag set), so the executed bounds
	// must stay a sound half-open over-approximation — one conjunct's own
	// bounds, whichever side the planner seeds the seek with — never the
	// intersection, which would drop doc 1 entirely.
	require.NotContains(t, explain.Sql, "['2','3']",
		"a multikey index must not seek the intersection; got: %s", explain.Sql)
	require.True(t, strings.Contains(explain.Sql, "'<string>')") || strings.Contains(explain.Sql, "['<number>'"),
		"a multikey index must serve wide (bracket-open) bounds; got: %s", explain.Sql)

	assertQueryCount(t, coll.Find(filter).IndexHint(hint), 3)

	it, err := coll.Find(filter).IndexHint(hint).Iter(ctx)
	require.NoError(t, err)
	n := 0
	for it.Next() {
		n++
	}
	require.NoError(t, it.Err())
	require.NoError(t, it.Close())
	assert.Equal(t, 3, n, "Iter must agree with Count")
}

// TestQueryCount_ScalarFirstCrossBoundDedup is the fail-before-fix gate for the
// scalar-first cross-bound shape: a mixed scalar/array index where a multi-key
// doc's array values
// straddle two $in bounds and each bound's first entry is scalar. The pre-fix
// countEntriesWithDedup peek-then-batch shortcut sees the scalar first entry,
// batch-counts the whole bound (including the array doc's multi-key entry),
// and double-counts the array doc → Count=4. The true distinct-doc count is 3,
// and Iter returns 3.
func TestQueryCount_ScalarFirstCrossBoundDedup(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "i05")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "x", Fields: []string{"x"}}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"x":5}`),      // scalar, small id → sorts first under value 5
		anyenc.MustParseJson(`{"id":2,"x":10}`),     // scalar, small id → sorts first under value 10
		anyenc.MustParseJson(`{"id":3,"x":[5,10]}`), // multi-key, straddles both bounds
	))

	const filter = `{"x":{"$in":[5,10]}}`
	// Force the index so the bug path (indexed CountOnly) is exercised — with
	// only 3 docs the cost model would otherwise pick FullScan (which filters
	// correctly and hides the bug).
	hint := IndexHint{IndexName: "x", Boost: 1_000_000}

	explain, err := coll.Find(filter).IndexHint(hint).Explain(ctx)
	require.NoError(t, err)
	require.Contains(t, explain.Sql, "IndexScan", "reproducer must take the index path; got: %s", explain.Sql)

	assertQueryCount(t, coll.Find(filter).IndexHint(hint), 3)

	it, err := coll.Find(filter).IndexHint(hint).Iter(ctx)
	require.NoError(t, err)
	n := 0
	for it.Next() {
		n++
	}
	require.NoError(t, it.Err())
	require.NoError(t, it.Close())
	assert.Equal(t, 3, n, "Iter must agree with Count")
}

// TestQueryCount_UniqueIndex_MultiKeyData_DedupsCorrectly is the fail-before-fix
// gate for the unique-index multi-key shape: a unique single-field index CAN
// hold an array doc (its elements
// are unique across docs). A multi-bound $in whose values are the doc's array
// elements routes through the unique CoverIter shortcut, which pre-fix hardcoded
// multiKey=false so DocDedup never collapsed the cross-bound repeats → Count=2.
// The true distinct-doc count is 1, and Iter returns 1.
func TestQueryCount_UniqueIndex_MultiKeyData_DedupsCorrectly(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "i06")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "x", Fields: []string{"x"}, Unique: true}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"x":["a","b"]}`),
	))

	const filter = `{"x":{"$in":["a","b"]}}`
	// Force the unique index so the CoverIter shortcut (where the bug lives) is
	// exercised rather than a FullScan over the single doc.
	hint := IndexHint{IndexName: "x", Boost: 1_000_000}

	explain, err := coll.Find(filter).IndexHint(hint).Explain(ctx)
	require.NoError(t, err)
	require.Contains(t, explain.Sql, "CoverLookup", "reproducer must take the unique CoverIter path; got: %s", explain.Sql)

	assertQueryCount(t, coll.Find(filter).IndexHint(hint), 1)

	it, err := coll.Find(filter).IndexHint(hint).Iter(ctx)
	require.NoError(t, err)
	n := 0
	for it.Next() {
		n++
	}
	require.NoError(t, it.Err())
	require.NoError(t, it.Close())
	assert.Equal(t, 1, n, "Iter must agree with Count")
}

// TestQueryCount_Compound_ArrayNotFirst_NoDoubleCount is the forward-looking
// guard for the Branch-2 gate (BLOCKER-1): a compound index whose array field
// is NOT the first field encodes the array's 0x06 tag mid-key, so the
// canonical-key probe (Seek 0x06) would miss it and a probe-trusting batch
// count would double-count. CountEntries routes ALL compound shapes to
// sort-dedup without probing, so the doc whose tags straddle both bounds is
// counted once. (Honest note: this passes because Branch 2 never probes
// compound — it is a regression guard, not a fail-before-fix reproducer.)
func TestQueryCount_Compound_ArrayNotFirst_NoDoubleCount(t *testing.T) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "compound_blocker1")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "pt", Fields: []string{"priority", "tags"}}))
	require.NoError(t, coll.Insert(ctx,
		anyenc.MustParseJson(`{"id":1,"priority":5,"tags":["a","b"]}`),
	))

	const filter = `{"priority":5,"tags":{"$in":["a","b"]}}`
	hint := IndexHint{IndexName: "pt", Boost: 1_000_000}

	explain, err := coll.Find(filter).IndexHint(hint).Explain(ctx)
	require.NoError(t, err)
	require.Contains(t, explain.Sql, "IndexScan", "must use the compound index; got: %s", explain.Sql)

	assertQueryCount(t, coll.Find(filter).IndexHint(hint), 1)

	it, err := coll.Find(filter).IndexHint(hint).Iter(ctx)
	require.NoError(t, err)
	n := 0
	for it.Next() {
		n++
	}
	require.NoError(t, it.Err())
	require.NoError(t, it.Close())
	assert.Equal(t, 1, n, "Iter must agree with Count")
}

func TestCollQuery_Explain(t *testing.T) {
	fx := newFixture(t)

	t.Run("no index", func(t *testing.T) {
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.Insert(ctx,
			anyenc.MustParseJson(`{"id":1, "a":"a1"}`),
			anyenc.MustParseJson(`{"id":2, "a":"a2"}`),
			anyenc.MustParseJson(`{"id":3, "a":"a3"}`),
			anyenc.MustParseJson(`{"id":4, "a":"a4"}`),
			anyenc.MustParseJson(`{"id":5, "a":"a5"}`),
		))

		explain, err := coll.Find(nil).Explain(ctx)
		require.NoError(t, err)
		assert.Contains(t, explain.Sql, "FullScan")
		assert.Empty(t, explain.Indexes)
	})
	t.Run("more than 1000", func(t *testing.T) {
		var builder strings.Builder
		builder.Grow(4000)
		builder.WriteString(`{"id":{"$in":[`)
		l := 999
		for i := 1; i <= l; i++ {
			builder.WriteString(strconv.Itoa(i))
			if i < l {
				builder.WriteString(",")
			}
		}
		builder.WriteString("]}}")
		result := builder.String()

		coll, _ := fx.CreateCollection(ctx, "test_foo")

		require.NoError(t, coll.Insert(ctx,
			anyenc.MustParseJson(`{"id":1, "a":"a1"}`),
			anyenc.MustParseJson(`{"id":2, "a":"a2"}`),
			anyenc.MustParseJson(`{"id":3, "a":"a3"}`),
			anyenc.MustParseJson(`{"id":4, "a":"a4"}`),
			anyenc.MustParseJson(`{"id":5, "a":"a5"}`),
		))

		explain, err := coll.Find(result).Explain(ctx)
		require.NoError(t, err)
		assert.NotEmpty(t, explain.Sql)
	})
	t.Run("simple index", func(t *testing.T) {
		coll, err := fx.CreateCollection(ctx, "test_simple_idx")
		require.NoError(t, err)
		require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Fields: []string{"a"}}))
