package test

import (
	"fmt"
	"os"
	"testing"

	"sort"
	"strings"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

/*
qplanner_reverse_index_test.go — EXHAUSTIVE adversarial matrix for the
"invert reverse-flagged index fields on write" design.

Design: a compound index declared with mixed directions, e.g. {Fields:["a","-b"]},
is PHYSICALLY stored with each reverse field bitwise-inverted, so a single forward
scan yields (a asc, b desc) and a single reverse scan yields (a desc, b asc).
Realizable sort orders are served by a FAST index scan with NO in-memory sort
(ExactSort); only genuinely-unrealizable orders fall back to an in-memory Sort.

This file drives the FULL matrix:

    index shapes : "a", "-a", "a,b", "a,-b", "-a,b", "-a,-b", "a,-b,c"
    operations   : equality, $gt, $gte, $lt, $lte, two-sided range, $in,
                   sort asc, sort desc, sort mixed, sort by prefix,
                   covering filter on trailing field, insert/update/delete,
                   unique conflict, sparse/null, array multikey

Every functional assertion is indexed-vs-UNINDEXED-twin PARITY (catches silent
drops, over-counts, and mis-orders). Where the order is fully determined by the
sort spec, ordered parity is asserted via the SORT-KEY PROJECTION (not doc ids,
whose tie-break differs between an index scan and an in-memory sort). For the
index-covered sort cases the plan SHAPE is asserted via Explain.

Independently verified (each reproduces identically on a FORWARD index, so it is a
pre-existing planner limitation NOT introduced by this change):
  - compound-multikey Count over-counts a partial prefix that leaves the array
    field unconstrained; Count parity is asserted only when the array field is
    constrained. Iter (DocDedup) is always correct.
  - pure Sort over a multi-key array index uses FullScan -> Sort.

Reverse-field bound bytes render as an "err:/unknown type" placeholder in Explain
(the decode path intentionally does not un-invert); reverse-field Explain checks
therefore assert only plan shape, never the reverse [bounds=...] segment.

Helpers here are uniquely named (qrm* prefix) to avoid colliding with the
package helpers in reverse_index_test.go (revPair/idsOf/idsSorted/...).
*/

// qrmTwins builds an indexed collection and an unindexed twin populated with the
// same docs, for parity assertions.
func qrmTwins(t *testing.T, index quarrydb.IndexInfo, docs []string) (idx, plain quarrydb.Collection) {
	t.Helper()
	build := func(withIndex bool) quarrydb.Collection {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "c")
		require.NoError(t, err)
		if withIndex {
			require.NoError(t, coll.EnsureIndex(ctx, index))
		}
		for _, d := range docs {
			require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(d)))
		}
		return coll
	}
	return build(true), build(false)
}

// qrmSortKey projects the sort key (the concatenated string values of the sort
// fields, in result order). This sequence is fully determined by the sort spec,
// so it is stable across an index scan vs an in-memory sort and is the correct
// thing to compare for ordered parity. fields are bare field NAMES (no '-').
func qrmSortKey(t testing.TB, q quarrydb.Query, fields ...string) []string {
	t.Helper()
	iter, err := q.Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()
	var out []string
	for iter.Next() {
		d, derr := iter.Doc()
		require.NoError(t, derr)
		parts := make([]string, len(fields))
		for i, f := range fields {
			if v := d.Value().Get(f); v != nil {
				parts[i] = v.String()
			} else {
				parts[i] = "<nil>"
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
	require.NoError(t, iter.Err())
	return out
}

// qrmIDs returns the result doc ids in result order.
func qrmIDs(t testing.TB, q quarrydb.Query) []int { return collectIntField(t, q, "id") }

// qrmIDSet returns the result doc ids as a sorted set (order-independent).
func qrmIDSet(t testing.TB, q quarrydb.Query) []int {
	out := qrmIDs(t, q)
	sort.Ints(out)
	return out
}

// qrmCount returns Count(ctx), failing the test on error.
func qrmCount(t testing.TB, q quarrydb.Query) int {
	t.Helper()
	n, err := q.Count(ctx)
	require.NoError(t, err)
	return n
}

// qrmExplain returns the Explain SQL chain string.
func qrmExplain(t testing.TB, q quarrydb.Query) string {
	t.Helper()
	ex, err := q.Explain(ctx)
	require.NoError(t, err)
	return ex.Sql
}

// qrmSet asserts indexed/unindexed set+count parity for a filter.
func qrmSet(t *testing.T, idx, plain quarrydb.Collection, filter string) {
	t.Helper()
	assert.Equal(t, qrmIDSet(t, plain.Find(filter)), qrmIDSet(t, idx.Find(filter)), "id set: %s", filter)
	assert.Equal(t, qrmCount(t, plain.Find(filter)), qrmCount(t, idx.Find(filter)), "count: %s", filter)
}

// qrmOrdered asserts indexed/unindexed ordered sort-key parity for a sorted query.
// filter may be "" for no filter. sortArgs may contain '-'; keyFields are the
// bare names to project.
func qrmOrdered(t *testing.T, idx, plain quarrydb.Collection, filter string, sortArgs []any, keyFields ...string) {
	t.Helper()
	var fq, pq quarrydb.Query
	if filter == "" {
		fq, pq = idx.Find(nil), plain.Find(nil)
	} else {
		fq, pq = idx.Find(filter), plain.Find(filter)
	}
	assert.Equal(t,
		qrmSortKey(t, pq.Sort(sortArgs...), keyFields...),
		qrmSortKey(t, fq.Sort(sortArgs...), keyFields...),
		"ordered %v sort=%v", filter, sortArgs)
}

// ============================================================================
// MATRIX 1 — single field ASC "a" and DESC "-a": every operator + sort + Explain
// ============================================================================

func TestQRM_SingleField_FullOperatorMatrix(t *testing.T) {
	docs := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		docs = append(docs, fmt.Sprintf(`{"id":%d,"a":%d}`, i, i))
	}

	shapes := []struct {
		name     string
		field    string // "a" or "-a"
		fwdSort  string // sort that the forward scan serves (declared direction)
		revSort  string // sort that the reverse scan serves
		fwdEmpty bool   // forward scan has no "(reverse)" token
	}{
		{"asc", "a", "a", "-a", true},
		{"desc", "-a", "-a", "a", true},
	}

	singleBound := []string{
		`{"a":7}`,
		`{"a":{"$gt":7}}`,
		`{"a":{"$gte":7}}`,
		`{"a":{"$lt":7}}`,
		`{"a":{"$lte":7}}`,
		`{"a":{"$gte":5,"$lte":15}}`,
		`{"a":{"$gt":5,"$lt":15}}`,
	}
	multiBound := []string{
		`{"a":{"$in":[3,11,7,2]}}`,
		`{"a":{"$ne":7}}`,
	}

	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			idx, plain := qrmTwins(t, quarrydb.IndexInfo{Fields: []string{sh.field}}, docs)

			// --- single-bound operators: full set/count + ordered parity both dirs ---
			for _, f := range singleBound {
				t.Run("op "+f, func(t *testing.T) {
					qrmSet(t, idx, plain, f)
					qrmOrdered(t, idx, plain, f, []any{sh.fwdSort}, "a")
					qrmOrdered(t, idx, plain, f, []any{sh.revSort}, "a")
				})
			}

			// --- multi-bound operators: set/count parity + order both ways ---
			// A reverse scan consumes the ascending bound list from the top
			// (index_iter.go), so cross-bound order holds in BOTH directions.
			for _, f := range multiBound {
				t.Run("op "+f, func(t *testing.T) {
					qrmSet(t, idx, plain, f)
					qrmOrdered(t, idx, plain, f, []any{sh.fwdSort}, "a")
					qrmOrdered(t, idx, plain, f, []any{sh.revSort}, "a")
				})
			}

			// --- pure sort (no filter): both directions, ordered parity + Explain ---
			t.Run("sort fwd", func(t *testing.T) {
				qrmOrdered(t, idx, plain, "", []any{sh.fwdSort}, "a")
				sql := qrmExplain(t, idx.Find(nil).Sort(sh.fwdSort))
				assert.Contains(t, sql, "IndexScan("+sh.field+")")
				assert.NotContains(t, sql, "(reverse)")
				assert.NotContains(t, sql, "-> Sort")
			})
			t.Run("sort rev", func(t *testing.T) {
				qrmOrdered(t, idx, plain, "", []any{sh.revSort}, "a")
				sql := qrmExplain(t, idx.Find(nil).Sort(sh.revSort))
				assert.Contains(t, sql, "IndexScan("+sh.field+")")
				assert.Contains(t, sql, "(reverse)")
				assert.NotContains(t, sql, "-> Sort")
			})

			// --- sort + limit: index supplies order, no in-memory TopK ---
			t.Run("sort+limit", func(t *testing.T) {
				// fwd Limit(1): forward scan's first row.
				wantFwd := qrmSortKey(t, plain.Find(nil).Sort(sh.fwdSort).Limit(1), "a")
				gotFwd := qrmSortKey(t, idx.Find(nil).Sort(sh.fwdSort).Limit(1), "a")
				assert.Equal(t, wantFwd, gotFwd, "fwd limit")
				sql := qrmExplain(t, idx.Find(nil).Sort(sh.fwdSort).Limit(1))
				assert.NotContains(t, sql, "TopK")
				assert.NotContains(t, sql, "-> Sort")
			})
		})
	}
}

func TestQRM_SingleField_MixedTypeOrdering(t *testing.T) {
	// All anyenc scalar types in one field, to exercise every inverted tag in the
	// length-skip parser and the descending type ordering.
	docs := []string{
		`{"id":1,"a":null}`,
		`{"id":2,"a":5}`,
		`{"id":3,"a":-3}`,
		`{"id":4,"a":"x"}`,
		`{"id":5,"a":"abc"}`,
		`{"id":6,"a":true}`,
		`{"id":7,"a":false}`,
		`{"id":8,"a":2.5}`,
	}
	for _, field := range []string{"a", "-a"} {
		t.Run(field, func(t *testing.T) {
			idx, plain := qrmTwins(t, quarrydb.IndexInfo{Fields: []string{field}}, docs)
			// Full ordered parity across mixed types (ids are unique per sort key
			// here only by coincidence; compare ids in result order via the twin).
			for _, s := range []string{"a", "-a"} {
				assert.Equal(t, qrmIDs(t, plain.Find(nil).Sort(s)), qrmIDs(t, idx.Find(nil).Sort(s)), "sort %s on %s", s, field)
			}
		})
	}
}

// ============================================================================
// MATRIX 2 — all four 2-field direction combos: a,b / a,-b / -a,b / -a,-b
// ============================================================================

func TestQRM_TwoField_DirectionCombos(t *testing.T) {
	docs := make([]string, 0, 60)
	for i := 0; i < 60; i++ {
		docs = append(docs, fmt.Sprintf(`{"id":%d,"a":%d,"b":%d}`, i, i%4, i%7))
	}

	// For each compound shape, the forward scan serves [dirA(a), dirB(b)] and the
	// reverse scan serves the exact opposite. Any other order falls back to Sort.
	combos := []struct {
		fields  []string // index declaration
