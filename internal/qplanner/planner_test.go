package qplanner

import (
	"bytes"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// mockSketch creates an IndexSketch where Estimate(level, key) always returns the
// given value at every level. It allocates enough levels to cover any compound
// index used in the planner tests.
func mockSketch(estimate uint64) *IndexSketch {
	s := NewIndexSketch(DefaultSketchSize, 8)
	// Set every bucket (across all levels) to the same value so any lookup at any
	// level returns ~estimate.
	for i := range s.Buckets {
		atomic.StoreUint64(&s.Buckets[i], estimate)
	}
	return s
}

func TestBuildPlan_NoIndexes_FullScan(t *testing.T) {
	plan := BuildPlan(&PlanParams{
		TotalDocs: 100,
	})
	assert.Equal(t, "FullScan", plan.Name)
	assert.Empty(t, plan.IndexName)
	assert.Contains(t, plan.String(), "FullScan")
}

func TestBuildPlan_NoFilter_FullScan(t *testing.T) {
	plan := BuildPlan(&PlanParams{
		Filter:    query.All{},
		TotalDocs: 100,
		Indexes: []CBOIndex{{
			Info:   &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch: mockSketch(10),
		}},
	})
	// No filter → no index bounds → full scan
	assert.Equal(t, "FullScan", plan.Name)
}

func TestBuildPlan_SelectiveIndex_IndexSeek(t *testing.T) {
	// A selective index (estimates 5 out of 1000 docs) should be cheaper than full scan.
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 42}`),
		TotalDocs: 1000,
		Indexes: []CBOIndex{{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:      mockSketch(5),
			Bounds:      mustParseBounds("a", `{"a": 42}`),
			PointLookup: true,
			BoundFields: 1,
		}},
	})
	assert.Equal(t, "IndexSeek", plan.Name)
	assert.Equal(t, "a", plan.IndexName)
	assert.True(t, plan.Cost < 1000*CostDocFetch, "index seek should be cheaper than full scan")
}

// TestBuildPlan_CompoundPrefix_SelectivePrefixBeatsFullScan is the motivating
// regression: index (a,b), query Find({a:42}) [+ Sort(b)]. The level-0 prefix
// sketch knows a=42 is selective (10 of 50000), so the planner picks the index.
// Before multi-level prefix sketches, selectivityForIndex fell back to the 0.5
// default for a partial prefix on a compound index, costing the index plan as if
// it touched half the collection and (for the no-sort case, always) choosing a
// full scan instead.
func TestBuildPlan_CompoundPrefix_SelectivePrefixBeatsFullScan(t *testing.T) {
	const totalDocs = 50000
	bounds := mustParseBounds("a", `{"a": 42}`)

	newIdx := func() CBOIndex {
		sk := NewIndexSketch(DefaultSketchSize, 2)
		for i := 0; i < 10; i++ {
			sk.Increment(0, bounds[0].Start) // a=42 → 10 entries at the prefix level
		}
		return CBOIndex{
			Info: &IndexInfo{
				Name: "ab", FieldNames: []string{"a", "b"},
				FieldPaths: [][]string{{"a"}, {"b"}},
			},
			Sketch:      sk,
			Bounds:      bounds,
			PointLookup: true,
			BoundFields: 1,    // only a is bound (a prefix of (a,b))
			ExactSort:   true, // (a,b) yields b-order once a is fixed
		}
	}

	filter := query.MustParseCondition(`{"a": 42}`)

	t.Run("no sort picks IndexSeek", func(t *testing.T) {
		plan := BuildPlan(&PlanParams{
			Filter:    filter,
			TotalDocs: totalDocs,
			Indexes:   []CBOIndex{newIdx()},
		})
		assert.Equal(t, "IndexSeek", plan.Name,
			"selective compound prefix must beat full scan")
	})

	t.Run("Sort(b) uses the index, not full scan", func(t *testing.T) {
		sorter := &sortFieldStub{fields: []query.SortField{{Field: "b"}}}
		plan := BuildPlan(&PlanParams{
			Filter:    filter,
			Sorter:    sorter,
			TotalDocs: totalDocs,
			Indexes:   []CBOIndex{newIdx()},
		})
		assert.NotEqual(t, "FullScan", plan.Name,
			"selective compound prefix with Sort(b) must use the index, not full scan")
	})
}

// TestBuildPlan_SparseIndex_NeUsesIndex is the sparse-cut regression: {a:{$ne:""}}
// on a sparse index where only a small fraction of docs have `a`. $ne is a range
// (two open bounds), so there is no point estimate; bounding the estimate by the
// index's own live entry count (EntryCount, far below totalDocs for a sparse
// index) lets the index win — scanning only the present entries is far cheaper
// than a full collection scan. A DENSE index with the same query must still pick
// FullScan, because $ne there genuinely touches ~the whole collection.
func TestBuildPlan_SparseIndex_NeUsesIndex(t *testing.T) {
	const totalDocs = 50000
	bounds := mustParseBounds("a", `{"a": {"$ne": ""}}`)
	require.Len(t, bounds, 2, "$ne compiles to two open bounds")

	newIdx := func(entryCount int) CBOIndex {
		sk := NewIndexSketch(DefaultSketchSize, 1)
		for i := 0; i < entryCount; i++ {
			// Only levelTotals[0] (== EntryCount(0)) matters here; the bucketed
			// counts are never consulted for a range predicate.
			sk.Increment(0, []byte{byte(i), byte(i >> 8)})
		}
		return CBOIndex{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:      sk,
			Bounds:      bounds,
			PointLookup: false, // $ne is not an equality lookup
			BoundFields: 1,
		}
	}

	filter := query.MustParseCondition(`{"a": {"$ne": ""}}`)

	t.Run("sparse index (500/50000 present) uses index", func(t *testing.T) {
		idx := newIdx(500)
		// A measured $ne spans the whole sparse index: 500 fetches.
		idx.rangeSel, idx.rangeSelTight = 1, 1
		plan := BuildPlan(&PlanParams{
			Filter:    filter,
			TotalDocs: totalDocs,
			Indexes:   []CBOIndex{idx},
		})
		assert.Equal(t, "IndexSeek", plan.Name,
			"sparse index presence cut must beat full scan")
	})

	t.Run("dense index ($ne ~ all) stays full scan", func(t *testing.T) {
		idx := newIdx(totalDocs)
		// What interpolation measures for $ne on a live index: both halves
		// together span the whole key space.
		idx.rangeSel, idx.rangeSelTight = 1, 1
		plan := BuildPlan(&PlanParams{
			Filter:    filter,
			TotalDocs: totalDocs,
			Indexes:   []CBOIndex{idx},
		})
		assert.Equal(t, "FullScan", plan.Name,
			"$ne on a dense index genuinely touches ~all docs; full scan is correct")
	})
}

// TestRangeEstimates_MultikeyEntries pins the entries-vs-documents split for an
// interpolated range on a fan-out index (three entries per document): the seek
// estimate is the in-range ENTRY count (one fetch per entry, dedup follows the
// fetch), while the document-side estimates cap it at the collection.
func TestRangeEstimates_MultikeyEntries(t *testing.T) {
	const totalDocs = 1000
	sk := NewIndexSketch(DefaultSketchSize, 1)
	for i := 0; i < 3*totalDocs; i++ {
		sk.Increment(0, []byte{byte(i), byte(i >> 8)})
	}
	idx := &CBOIndex{
		Info:        &IndexInfo{Name: "tags", FieldNames: []string{"tags"}},
		Sketch:      sk,
		Bounds:      mustParseBounds("tags", `{"tags": {"$gt": 5}}`),
		BoundFields: 1,
	}
	assert.Equal(t, 3000.0, indexEntries(idx, totalDocs))
	assert.Equal(t, 1000.0, indexPopulation(idx, totalDocs), "documents never exceed the collection")

	idx.rangeSel = 0.01
	assert.InDelta(t, 30.0, estimateIndexDocsWithFieldSel(idx, totalDocs, nil), 1e-9,
		"seek pays one fetch per in-range entry")
	assert.InDelta(t, 0.03, selectivityForIndex(idx, totalDocs), 1e-9,
		"up to 30 of 1000 documents match")

	idx.rangeSel = 0.5
	assert.InDelta(t, 1000.0, rangeDocs(idx, idx.rangeSel, totalDocs), 1e-9,
		"1500 in-range entries collapse to at most the collection")
}

// TestBuildPlan_RangeBreakEven pins the full-scan price against the index
// path: a measured range below the 50% break-even seeks, one above it scans.
func TestBuildPlan_RangeBreakEven(t *testing.T) {
	const totalDocs = 10000
	filter := query.MustParseCondition(`{"a": {"$gt": 5}}`)
	plan := func(f float64) *Plan {
		idx := CBOIndex{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Bounds:      mustParseBounds("a", `{"a": {"$gt": 5}}`),
			BoundFields: 1,
		}
		idx.rangeSel, idx.rangeSelTight = f, f
		return BuildPlan(&PlanParams{Filter: filter, TotalDocs: totalDocs, Indexes: []CBOIndex{idx}})
	}
	assert.Equal(t, "IndexSeek", plan(0.3).Name, "a 30% range is cheaper through the index")
	assert.Equal(t, "FullScan", plan(0.7).Name, "a 70% range is cheaper as a scan")
}

// TestRangeEstimates_MeasuredBroadRange: a measured fraction is adopted as it
// is, above the unmeasured default too — the break-even, not a cap on the
// estimate, keeps a broad range off the index.
func TestRangeEstimates_MeasuredBroadRange(t *testing.T) {
	const totalDocs = 1000
	filter := query.MustParseCondition(`{"a": {"$gt": 5}}`)
	idx := CBOIndex{
		Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
		Bounds:      mustParseBounds("a", `{"a": {"$gt": 5}}`),
		BoundFields: 1,
	}
	idx.rangeSel, idx.rangeSelTight = 0.8, 0.8
	assert.InDelta(t, 0.8, selectivityForIndex(&idx, totalDocs), 1e-9)
	assert.InDelta(t, 800, estimateIndexDocsWithFieldSel(&idx, totalDocs, nil), 1e-9)
	br := &BoundsResult{}
	br.Build([]*IndexInfo{idx.Info}, filter)
	assert.InDelta(t, 0.8, calculateSelectivity(filter, []CBOIndex{idx}, totalDocs, br), 1e-9)
}

// TestBuildPlan_NoExplainKeepsChoice: NoExplain drops the candidate report
// and its allocations, and nothing else — the chosen plan is the same.
func TestBuildPlan_NoExplainKeepsChoice(t *testing.T) {
	const totalDocs = 1000
	filter := query.MustParseCondition(`{"a": {"$gt": 5}}`)
	build := func(noExplain bool) *Plan {
		idx := CBOIndex{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Bounds:      mustParseBounds("a", `{"a": {"$gt": 5}}`),
			BoundFields: 1,
			ExactSort:   true,
		}
		idx.rangeSel, idx.rangeSelTight = 0.1, 0.1
		return BuildPlan(&PlanParams{
			Filter:    filter,
			Sorter:    mustParseSort("a"),
			TotalDocs: totalDocs,
			Limit:     10,
			Indexes:   []CBOIndex{idx},
			NoExplain: noExplain,
		})
	}
	full, bare := build(false), build(true)
	assert.NotEmpty(t, full.Explain.Candidates)
	assert.Empty(t, bare.Explain.Candidates)
	assert.Equal(t, full.Name, bare.Name)
	assert.Equal(t, full.IndexName, bare.IndexName)
	assert.Equal(t, full.Cost, bare.Cost)
	assert.Equal(t, full.Explain.Selectivity, bare.Explain.Selectivity)

	withReport := testing.AllocsPerRun(50, func() { build(false) })
	without := testing.AllocsPerRun(50, func() { build(true) })
	assert.Less(t, without, withReport, "the report's names and closures must not be built")
}

// TestBuildPlan_OrderedScanPricesEntries: an ordered index scan walks and
// fetches ENTRIES, so on a fan-out index its population is the in-range entry
// count, not the capped document count, and a LIMIT needs proportionally more
// rows.
func TestBuildPlan_OrderedScanPricesEntries(t *testing.T) {
	const totalDocs = 1000
	sk := NewIndexSketch(DefaultSketchSize, 1)
	for i := 0; i < 3*totalDocs; i++ {
		sk.Increment(0, []byte{byte(i), byte(i >> 8)})
	}
	filter := query.MustParseCondition(`{"tags": {"$gt": 5}}`)
	build := func(limit int) *Plan {
		idx := CBOIndex{
			Info:        &IndexInfo{Name: "tags", FieldNames: []string{"tags"}},
			Sketch:      sk,
			Bounds:      mustParseBounds("tags", `{"tags": {"$gt": 5}}`),
			BoundFields: 1,
			ExactSort:   true,
		}
		idx.rangeSel, idx.rangeSelTight = 0.5, 0.5 // 1500 of 3000 entries, every document
		return BuildPlan(&PlanParams{
			Filter:    filter,
			Sorter:    mustParseSort("tags"),
			TotalDocs: totalDocs,
			Limit:     limit,
			Indexes:   []CBOIndex{idx},
		})
	}
	scanCost := func(p *Plan) float64 {
		for _, c := range p.Explain.Candidates {
			if c.Name == "IndexScan(tags)" {
				return c.Cost
			}
		}
		t.Fatalf("no IndexScan candidate in %v", p.Explain.Candidates)
		return 0
	}
	assert.InDelta(t, 1500*(CostIndexSeek+CostDocFetch+CostFilter), scanCost(build(0)), 1e-9,
		"no LIMIT: every in-range entry is walked and fetched")
	assert.InDelta(t, 15*(CostIndexSeek+CostDocFetch+CostFilter), scanCost(build(10)), 1e-9,
		"LIMIT 10 over 1.5 entries per document walks 15 rows")
}

// TestBuildPlan_PresenceScanPricesEntries: a presence scan over a sparse
// fan-out index walks and fetches every entry, more than the documents it
// holds.
func TestBuildPlan_PresenceScanPricesEntries(t *testing.T) {
	const totalDocs = 100
	sk := NewIndexSketch(DefaultSketchSize, 1)
	for i := 0; i < 300; i++ {
		sk.Increment(0, []byte{byte(i), byte(i >> 8)})
	}
	idx := CBOIndex{
		Info:   &IndexInfo{Name: "tags", FieldNames: []string{"tags"}, FieldPaths: [][]string{{"tags"}}, Sparse: true},
		Sketch: sk,
	}
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"tags": {"$exists": true}}`),
		TotalDocs: totalDocs,
		Indexes:   []CBOIndex{idx},
	})
	for _, c := range plan.Explain.Candidates {
		if c.Name == "IndexSeek(tags)" {
			assert.InDelta(t, CostIndexSeek+300*(CostDocFetch+CostFilter+CostSeqRead), c.Cost, 1e-9)
			return
		}
	}
	t.Fatalf("no presence-scan candidate in %v", plan.Explain.Candidates)
}

// TestIndexCoversFilter_RejectsUncoveredField is the defensive regression for
// the field-coverage check: a filter touching a field not in the index is
// never reported as covered, and empty index bounds are never covered.
func TestIndexCoversFilter_RejectsUncoveredField(t *testing.T) {
	pointBound := query.Bounds{{
		Start:        anyenc.AppendAnyValue(nil, 1),
		End:          anyenc.AppendAnyValue(nil, 1),
		StartInclude: true,
		EndInclude:   true,
	}}
	idx := &CBOIndex{
		Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
		Bounds:      pointBound,
		BoundFields: 1, // "a" pinned by the point bound
	}

	assert.False(t, indexCoversFilter(idx, query.MustParseCondition(`{"a":1,"b":2}`)),
		"a predicate on an uncovered field must not be reported as covered")
	assert.True(t, indexCoversFilter(idx, query.MustParseCondition(`{"a":1}`)),
		"a predicate fully on the indexed field is covered")

	// Empty bounds are rejected by the len(idx.Bounds)==0 early-return.
	idxEmpty := &CBOIndex{Info: &IndexInfo{Name: "a", FieldNames: []string{"a"}}}
	assert.False(t, indexCoversFilter(idxEmpty, query.MustParseCondition(`{"a":1}`)),
		"empty bounds must not be reported as covered")
}

// TestIndexCoversFilter_GatesMultiPredicateField pins the CountOnly fast-path gate.
// Once And.IndexBounds over-approximates (its bounds are a superset of the
// matches — required for array/multi-key correctness, see And.IndexBounds), the
// CountOnly fast path, which skips the FilterIter, is sound only when each
// covered field carries a SINGLE predicate so the bounds equal the matches
// exactly. A field with two predicates — a same-field $and, an inline
// {$in,$gte}, or a two-sided range — must NOT be reported as covered. Single
// predicates and compound point lookups stay covered.
func TestIndexCoversFilter_GatesMultiPredicateField(t *testing.T) {
	idxA := &CBOIndex{
		Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
		Bounds:      mustParseBounds("a", `{"a":1}`),
		BoundFields: 1, // "a" is pinned by the bound prefix
	}

	// Rejected: more than one predicate on the single covered field.
	for _, f := range []string{
		`{"a":{"$in":[1,2]},"$and":[{"a":{"$gte":5}}]}`, // same-field $and
		`{"a":{"$in":[1,2],"$gte":5}}`,                  // inline multi-op
		`{"a":{"$gte":2,"$lte":3}}`,                     // two-sided range
	} {
		assert.False(t, indexCoversFilter(idxA, query.MustParseCondition(f)),
			"multi-predicate field must not be covered (over-approx bounds): %s", f)
	}

	// Covered: exactly one predicate on the field.
	for _, f := range []string{
		`{"a":1}`,
		`{"a":{"$in":[1,2,3]}}`,
	} {
		assert.True(t, indexCoversFilter(idxA, query.MustParseCondition(f)),
			"single-predicate field must stay covered: %s", f)
	}

	// Covered: a compound point lookup that pins BOTH fields via the bound
	// prefix (BoundFields == 2) keeps one predicate per field, so the fast path
	// (CountEntries over the compound index) must remain available.
	idxAB := &CBOIndex{
		Info:        &IndexInfo{Name: "ab", FieldNames: []string{"a", "b"}},
		Bounds:      mustParseBounds("a", `{"a":1}`),
		BoundFields: 2, // both a and b pinned by the equality-equality bound chain
	}
	assert.True(t, indexCoversFilter(idxAB, query.MustParseCondition(`{"a":1,"b":2}`)),
		"compound point lookup (one predicate per field) must stay covered")

	// NOT covered: skip-middle — a trailing equality field (c) lies BEYOND the
	// bounded prefix [a], so the bounds don't enforce it and the covering-count
	// fast path would over-count. Must fall through to the FilterIter path.
	idxABC := &CBOIndex{
		Info:        &IndexInfo{Name: "abc", FieldNames: []string{"a", "b", "c"}},
		Bounds:      mustParseBounds("a", `{"a":1}`),
		BoundFields: 1, // only a is pinned; b unconstrained breaks the chain
	}
	assert.False(t, indexCoversFilter(idxABC, query.MustParseCondition(`{"a":1,"c":0}`)),
		"skip-middle filter field beyond the bound prefix must NOT be covered")
}

func TestBuildPlan_IndexScan_SortWithLimit(t *testing.T) {
	// Sort on indexed field with LIMIT: IndexScan should win.
	plan := BuildPlan(&PlanParams{
		Filter:    query.All{},
		Sorter:    mustParseSort("a"),
		Limit:     10,
		TotalDocs: 1000,
		Indexes: []CBOIndex{{
			Info:      &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:    mockSketch(0),
			ExactSort: true,
		}},
	})
	assert.Equal(t, "IndexScan", plan.Name)
	assert.Equal(t, "a", plan.IndexName)
}

func TestBuildPlan_IndexScan_SortWithoutLimit(t *testing.T) {
	// Sort on indexed field without LIMIT: IndexScan still avoids in-memory sort.
	plan := BuildPlan(&PlanParams{
		Filter:    query.All{},
		Sorter:    mustParseSort("a"),
		TotalDocs: 100,
		Indexes: []CBOIndex{{
			Info:      &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:    mockSketch(0),
			ExactSort: true,
		}},
	})
	// IndexScan cost = 100*(0+2+0.5)=250, FullScan = 250 + sortCost
	// IndexScan should win because no sort penalty
	assert.Equal(t, "IndexScan", plan.Name)
}

// TestComputeFullScanCost_SortAddsMaterialize pins the exact-sort boost: a
// full-scan sort pays both the n*log2(n) swap term AND a linear CostMaterialize
// per buffered row, so an order-providing index scan (which streams) is favored.
func TestComputeFullScanCost_SortAddsMaterialize(t *testing.T) {
	const totalDocs = 1000.0
	const yield = 800.0
	noSort := computeFullScanCost(totalDocs, yield, false, false, 0)
	withSort := computeFullScanCost(totalDocs, yield, true, false, 0)

	want := noSort + sortCost(yield) + yield*CostMaterialize
	assert.InDelta(t, want, withSort, 1e-9)

	// Under a LIMIT the sort is a heap of limit+offset rows: each row costs
	// an insert into it, and only those rows are materialized.
	topK := computeFullScanCost(totalDocs, yield, true, false, 5)
	assert.InDelta(t, noSort+yield*math.Log2(6)*CostSortSwap+5*CostMaterialize, topK, 1e-9)
	assert.InDelta(t, withSort, computeFullScanCost(totalDocs, yield, true, false, yield), 1e-9,
		"a LIMIT at or past the yield is a full sort")
	assert.Greater(t, withSort-noSort, sortCost(yield),
		"materialize must add cost beyond the swap term alone")
}

// TestBuildPlan_PoorSelectivitySort_StaysFullScan is the protection regression
// for the exact-sort boost: a poorly-selective filter on a NON-indexed field with
// an ORDER BY that an index satisfies must NOT flip to an ordered index scan,
// because that scan would random-fetch the whole collection to evaluate the
// filter. The per-row fetch cost keeps full-scan+sort cheaper. (Mirrors the
// expert-validated "WHERE unindexed_b=x ORDER BY a" failure mode.)
func TestBuildPlan_PoorSelectivitySort_StaysFullScan(t *testing.T) {
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"b": 5}`), // b is not in the index
		Sorter:    mustParseSort("a"),
		TotalDocs: 50000,
		Indexes: []CBOIndex{{
			Info:      &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:    mockSketch(0),
			ExactSort: true, // covers ORDER BY a, but has no bounds (filter is on b)
		}},
	})
	assert.Equal(t, "FullScan", plan.Name,
		"ordered scan that must fetch ~all docs to filter must lose to full-scan+sort")
}

func TestBuildPlan_LowSelectivity_FullScan(t *testing.T) {
	// When index estimates most of the collection, full scan is cheaper
	// because sequential reads + filter is cheaper than seek + random fetch + filter.
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 42}`),
		TotalDocs: 100,
		Indexes: []CBOIndex{{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:      mockSketch(100), // every doc matches
			Bounds:      mustParseBounds("a", `{"a": 42}`),
			PointLookup: true,
			BoundFields: 1,
		}},
	})
	assert.Equal(t, "FullScan", plan.Name)
}

// TestCoverChecks_InexactBounds pins that a covered field whose bounds are a
// superset of its predicate ($regex beyond an anchored literal, or any
// $regex on a reverse-flagged field, $type null, $elemMatch) never lets a
// plan skip the residual filter — through the bound prefix (count fast
// path) or the ordered-scan elision that also counts IndexFilterIter
// equality fields.
func TestCoverChecks_InexactBounds(t *testing.T) {
	idxAZ := func(cond string, reverse bool) *CBOIndex {
		info := &IndexInfo{Name: "az", FieldNames: []string{"a", "z"}, Reverse: []bool{reverse, false}}
		bounds, n := ComputeIndexBounds(info, buildBoundsResult(info, query.MustParseCondition(cond)))
		return &CBOIndex{Info: info, Bounds: bounds, BoundFields: n}
	}
	zEq := []IndexFieldFilter{{FieldIdx: 1, MatchValue: anyenc.AppendAnyValue(nil, 1)}}
	for _, f := range []string{
		`{"z":1,"a":{"$regex":"^ab.*c"}}`,
		`{"z":1,"a":{"$regex":"^abc$"}}`,
		`{"z":1,"a":{"$type":"null"}}`,
		`{"z":1,"a":{"$elemMatch":{"$gt":1}}}`,
	} {
		cond := query.MustParseCondition(f)
		for _, reverse := range []bool{false, true} {
			idx := idxAZ(f, reverse)
			require.NotEmpty(t, idx.Bounds, f)
			assert.False(t, indexScanCoversFilter(idx, zEq, cond), "residual must stay: %s reverse=%v", f, reverse)
			assert.False(t, indexCoversFilter(idx, cond), "count must keep the filter: %s reverse=%v", f, reverse)
		}
	}
	// A whole anchored literal is exact ascending only: the reverse transform
	// pads the prefix-derived bound past the group's neighbours.
	literal := query.MustParseCondition(`{"z":1,"a":{"$regex":"^ab"}}`)
	assert.True(t, indexScanCoversFilter(idxAZ(`{"z":1,"a":{"$regex":"^ab"}}`, false), zEq, literal))
	assert.False(t, indexScanCoversFilter(idxAZ(`{"z":1,"a":{"$regex":"^ab"}}`, true), zEq, literal))
	for _, f := range []string{
		`{"z":1,"a":{"$type":"string"}}`,
		`{"z":1,"a":{"$gt":1}}`,
		`{"z":1,"a":null}`,
	} {
		cond := query.MustParseCondition(f)
		for _, reverse := range []bool{false, true} {
			assert.True(t, indexScanCoversFilter(idxAZ(f, reverse), zEq, cond), "exact bounds elide the residual: %s reverse=%v", f, reverse)
		}
	}
	// The verify chain sees the same screen, for covered and uncovered
	// fields alike.
	assert.Nil(t, collectUncoveredFilterFields(query.MustParseCondition(`{"a":{"$regex":"^ab"},"b":1}`), []string{"b"}, nil))
	assert.Equal(t, []string{"b"}, collectUncoveredFilterFields(query.MustParseCondition(`{"a":{"$regex":"^ab"},"b":1}`), []string{"a"}, nil))
	assert.Nil(t, collectUncoveredFilterFields(query.MustParseCondition(`{"a":{"$regex":"^ab"},"b":1}`), []string{"a"}, []bool{true}))
}

func TestBuildPlan_UniqueIndex_CoverLookup(t *testing.T) {
	bounds := mustParseBounds("a", `{"a": 42}`)
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 42}`),
		TotalDocs: 1000,
		Indexes: []CBOIndex{{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}, Unique: true},
			Sketch:      mockSketch(1),
			Bounds:      bounds,
			PointLookup: true,
			BoundFields: 1,
		}},
	})
	assert.Equal(t, "IndexSeek", plan.Name)
	assert.Contains(t, plan.String(), "CoverLookup")
}

// TestBuildPlan_UniqueIndexPointLookup_NoFlipAtScale is the regression for the
// sketch-floor plan flip: with ~N/DefaultSketchSize distinct values per bucket,
// a unique-index point lookup's sketch estimate grows with the collection while
// the true row count stays 1. Past ~150k docs the inflated estimate made
// IndexSeek lose to a LIMIT-capped FullScan (fullScanEffective = limit/pTotal
// collapses when pTotal is also sketch-derived). A full-key equality on a
// UNIQUE index must be priced at len(bounds) rows, never the sketch.
func TestBuildPlan_UniqueIndexPointLookup_NoFlipAtScale(t *testing.T) {
	const totalDocs = 175000
	// The bucket load a 1024-bucket sketch reports for a value occurring once.
	inflated := uint64(totalDocs / DefaultSketchSize * 3) // a hot bucket
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"id": "bafyrei42"}`),
		TotalDocs: totalDocs,
		Limit:     1,
		Indexes: []CBOIndex{{
			Info:        &IndexInfo{Name: "id", FieldNames: []string{"id"}, Unique: true},
			Sketch:      mockSketch(inflated),
			Bounds:      mustParseBounds("id", `{"id": "bafyrei42"}`),
			PointLookup: true,
			BoundFields: 1,
		}},
	})
	assert.Equal(t, "IndexSeek", plan.Name)
	for _, c := range plan.Explain.Candidates {
		if c.Name != "FullScan" {
			assert.Equal(t, float64(1), c.EstRows, "unique point lookup must be priced at 1 row")
		}
	}
}

// TestBuildPlan_UniqueIndexPointLookup_OrderIndependent: the unique bypass in
// calculateSelectivity must fire even when another index containing the same
// field is iterated first — fields are priced by whichever index claims them
// first, so without the unique-first pass a compound index claims the field
// with a sketch-bucket (or DefaultRangeSelectivity for a non-leading field)
// estimate and pTotal — which feeds estimatedYield and every candidate's
// filtered-yield comparison — inflates by orders of magnitude.
func TestBuildPlan_UniqueIndexPointLookup_OrderIndependent(t *testing.T) {
	const totalDocs = 175000
	inflated := uint64(totalDocs / DefaultSketchSize * 3)
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"id": "bafyrei42"}`),
		TotalDocs: totalDocs,
		Limit:     1,
		Indexes: []CBOIndex{
			{
				// Compound non-unique index with `id` at a NON-leading position,
				// listed before the unique index: pre-fix it claimed the field at
				// DefaultRangeSelectivity (fi>0 skips both equality branches).
				Info:        &IndexInfo{Name: "space_id", FieldNames: []string{"space", "id"}},
				Sketch:      mockSketch(inflated),
				PointLookup: false,
				BoundFields: 0,
			},
			{
				Info:        &IndexInfo{Name: "id", FieldNames: []string{"id"}, Unique: true},
				Sketch:      mockSketch(inflated),
				Bounds:      mustParseBounds("id", `{"id": "bafyrei42"}`),
				PointLookup: true,
				BoundFields: 1,
			},
		},
	})
	assert.Equal(t, "IndexSeek", plan.Name)
	assert.Equal(t, "id", plan.IndexName)
	// Without the unique-first pass the compound index claims `id` at
	// DefaultRangeSelectivity; the unique claim prices it 1/totalDocs.
	assert.Less(t, plan.Explain.Selectivity, 1e-4)
}

func TestUniqueFullKeyDocs(t *testing.T) {
	bounds := mustParseBounds("a", `{"a": 42}`)
	uniqueSingle := CBOIndex{
		Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}, Unique: true},
		Bounds:      bounds,
		PointLookup: true,
		BoundFields: 1,
	}
	docs, ok := uniqueFullKeyDocs(&uniqueSingle)
	assert.True(t, ok)
	assert.Equal(t, float64(1), docs)

	nonUnique := uniqueSingle
	nonUnique.Info = &IndexInfo{Name: "a", FieldNames: []string{"a"}}
	_, ok = uniqueFullKeyDocs(&nonUnique)
	assert.False(t, ok)

	rangeLookup := uniqueSingle
	rangeLookup.PointLookup = false
	_, ok = uniqueFullKeyDocs(&rangeLookup)
	assert.False(t, ok)

	// Partial prefix on a compound unique index: uniqueness of (a,b) bounds
	// nothing for a=x alone.
	partialPrefix := uniqueSingle
	partialPrefix.Info = &IndexInfo{Name: "ab", FieldNames: []string{"a", "b"}, Unique: true}
	partialPrefix.BoundFields = 1
	_, ok = uniqueFullKeyDocs(&partialPrefix)
	assert.False(t, ok)
}

func TestBuildPlan_IndexHint(t *testing.T) {
	boundsA := mustParseBounds("a", `{"a": 1}`)
	boundsB := mustParseBounds("b", `{"b": 2}`)

	// Without hint: both indexes have similar cost
	planNoHint := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 1, "b": 2}`),
		TotalDocs: 100,
		Indexes: []CBOIndex{
			{
				Info:   &IndexInfo{Name: "a", FieldNames: []string{"a"}},
				Sketch: mockSketch(10), Bounds: boundsA,
				PointLookup: true, BoundFields: 1,
			},
			{
				Info:   &IndexInfo{Name: "b", FieldNames: []string{"b"}},
				Sketch: mockSketch(14), Bounds: boundsB,
				PointLookup: true, BoundFields: 1,
			},
		},
	})
	// "a" should win (lower estimate = cheaper)
	assert.Equal(t, "a", planNoHint.IndexName)

	// With hint boosting "b" by 100: "b" should win
	planHinted := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 1, "b": 2}`),
		TotalDocs: 100,
		Indexes: []CBOIndex{
			{
				Info:   &IndexInfo{Name: "a", FieldNames: []string{"a"}},
				Sketch: mockSketch(10), Bounds: boundsA,
				PointLookup: true, BoundFields: 1,
			},
			{
				Info:   &IndexInfo{Name: "b", FieldNames: []string{"b"}},
				Sketch: mockSketch(14), Bounds: boundsB,
				PointLookup: true, BoundFields: 1,
			},
		},
		IndexHints: []IndexHintParam{{IndexName: "b", Boost: 100}},
	})
	assert.Equal(t, "b", planHinted.IndexName)
}

func TestBuildPlan_TotalDocsZero(t *testing.T) {
	plan := BuildPlan(&PlanParams{
		TotalDocs: 0,
	})
	assert.Equal(t, "FullScan", plan.Name)
	assert.NotNil(t, plan.Root)
}

func TestBuildPlan_SingleDoc(t *testing.T) {
	bounds := mustParseBounds("a", `{"a": 1}`)
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"a": 1}`),
		TotalDocs: 1,
		Indexes: []CBOIndex{{
			Info:        &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			Sketch:      mockSketch(1),
			Bounds:      bounds,
			PointLookup: true,
			BoundFields: 1,
		}},
	})
	// With 1 doc, FullScan is cheaper than index seek overhead
	assert.Equal(t, "FullScan", plan.Name)
}

func TestBuildPlan_IDBounds_FullScan(t *testing.T) {
	// When idBounds are specific point lookups, FullScan cost is based on len(idBounds)
	plan := BuildPlan(&PlanParams{
		Filter:    query.MustParseCondition(`{"id": {"$in": [2, 5]}}`),
		Sorter:    mustParseSort("-a"),
		TotalDocs: 100,
		IDBounds: query.Bounds{
			{Start: []byte{2}, End: []byte{2}, StartInclude: true, EndInclude: true},
			{Start: []byte{5}, End: []byte{5}, StartInclude: true, EndInclude: true},
		},
		Indexes: []CBOIndex{{
			Info:      &IndexInfo{Name: "a", FieldNames: []string{"a"}},
			ExactSort: true,
		}},
	})
	// FullScan with 2 idBounds + sort should be cheaper than IndexScan of 100 docs
	assert.Equal(t, "FullScan", plan.Name)
}

func TestCalculateSelectivity_NoFilter(t *testing.T) {
	p := calculateSelectivity(nil, nil, 100, nil)
	assert.Equal(t, 1.0, p)
}

func TestCalculateSelectivity_AllFilter(t *testing.T) {
	p := calculateSelectivity(query.All{}, nil, 100, nil)
	assert.Equal(t, 1.0, p)
}

func TestCalculateSelectivity_NoIndexes(t *testing.T) {
	p := calculateSelectivity(query.MustParseCondition(`{"a": 1}`), nil, 100, nil)
	assert.Equal(t, DefaultRangeSelectivity, p)
}

func TestIndexSortMatch_ExactMatch(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a", "b"}}
	exact, partial, ms := IndexSortMatch(idx, []query.SortField{
		{Field: "a"},
		{Field: "b"},
	}, 0)
	assert.True(t, exact)
	assert.False(t, partial)
	assert.Equal(t, 0, ms)
}

func TestIndexSortMatch_PartialMatch(t *testing.T) {
	// Index (a, b, c), sort on (a) → all sort fields matched = exactSort
	idx := &IndexInfo{FieldNames: []string{"a", "b", "c"}}
	exact, partial, _ := IndexSortMatch(idx, []query.SortField{
		{Field: "a"},
	}, 0)
	assert.True(t, exact)
	assert.False(t, partial)

	// Index (a, b, c), sort on (a, b, d) → first 2 matched but not all = partialSort
	exact2, partial2, _ := IndexSortMatch(idx, []query.SortField{
		{Field: "a"},
		{Field: "b"},
		{Field: "d"},
	}, 0)
	assert.False(t, exact2)
	assert.True(t, partial2)
}

func TestIndexSortMatch_NoMatch(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a", "b"}}
	exact, partial, _ := IndexSortMatch(idx, []query.SortField{
		{Field: "c"},
	}, 0)
	assert.False(t, exact)
	assert.False(t, partial)
}

func TestIndexSortMatch_EqualityPrefix(t *testing.T) {
	// Index (a, b), filter pins a, sort on b → should match via prefix skip
	idx := &IndexInfo{FieldNames: []string{"a", "b"}}
	exact, partial, ms := IndexSortMatch(idx, []query.SortField{
		{Field: "b"},
	}, 1)
	assert.True(t, exact)
	assert.False(t, partial)
	assert.Equal(t, 1, ms, "matched run starts at the equality-pinned prefix position")
}

func TestIndexSortMatch_FullyPinned(t *testing.T) {
	// Index (a), filter pins a, sort on a → should still match (Try 1)
	idx := &IndexInfo{FieldNames: []string{"a"}}
	exact, partial, _ := IndexSortMatch(idx, []query.SortField{
		{Field: "a"},
	}, 1)
	assert.True(t, exact)
	assert.False(t, partial)
}

func TestAllBoundsFixed(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		assert.True(t, AllBoundsFixed(nil))
	})
	t.Run("point lookup", func(t *testing.T) {
		assert.True(t, AllBoundsFixed(query.Bounds{
			{Start: []byte{1}, End: []byte{1}, StartInclude: true, EndInclude: true},
		}))
		// Start == End with an exclusive side is an empty range, not a point.
		assert.False(t, AllBoundsFixed(query.Bounds{
			{Start: []byte{1}, End: []byte{1}, StartInclude: true},
		}))
	})
	t.Run("range", func(t *testing.T) {
		assert.False(t, AllBoundsFixed(query.Bounds{
			{Start: []byte{1}, End: []byte{5}},
		}))
	})
}

func buildBoundsResult(idx *IndexInfo, cond query.Filter) *BoundsResult {
	var br BoundsResult
	br.Build([]*IndexInfo{idx}, cond)
	return &br
}

// TestComputeIndexBounds_CompoundScratchOneAlloc pins that a two-field
// compound chain allocates its scratch once (arena and both bound sets).
func TestComputeIndexBounds_CompoundScratchOneAlloc(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a", "b"}}
	br := buildBoundsResult(idx, query.MustParseCondition(`{"a": 1, "b": {"$gt": 2}}`))
	bounds, chainLen := ComputeIndexBounds(idx, br)
	require.Equal(t, 2, chainLen)
	require.Len(t, bounds, 1)
	allocs := testing.AllocsPerRun(50, func() { ComputeIndexBounds(idx, br) })
	assert.Equal(t, 1.0, allocs, "one scratch allocation per compound chain")
}

func TestComputeIndexBounds_SingleField(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a"}}
	cond := query.MustParseCondition(`{"a": 5}`)
	bounds, chainLen := ComputeIndexBounds(idx, buildBoundsResult(idx, cond))
	require.True(t, len(bounds) > 0, "should produce bounds for equality")
	assert.Equal(t, 1, chainLen)
}

func TestComputeIndexBounds_CompoundField(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a", "b"}}
	cond := query.MustParseCondition(`{"a": 5, "b": 3}`)
	bounds, chainLen := ComputeIndexBounds(idx, buildBoundsResult(idx, cond))
	require.True(t, len(bounds) > 0, "should produce compound bounds")
	assert.Equal(t, 2, chainLen)
}

func TestComputeIndexBounds_PartialCompound(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"a", "b", "c"}}
	cond := query.MustParseCondition(`{"a": 5}`)
	bounds, chainLen := ComputeIndexBounds(idx, buildBoundsResult(idx, cond))
	require.True(t, len(bounds) > 0)
	assert.Equal(t, 1, chainLen) // only first field has bounds
}

func TestComputeIndexBounds_NoMatch(t *testing.T) {
	idx := &IndexInfo{FieldNames: []string{"x"}}
	cond := query.MustParseCondition(`{"a": 5}`)
	bounds, chainLen := ComputeIndexBounds(idx, buildBoundsResult(idx, cond))
	assert.Nil(t, bounds)
	assert.Equal(t, 0, chainLen)
}

func TestAdjustBoundsForNonUnique(t *testing.T) {
	bounds := query.Bounds{
		{Start: []byte{1}, End: []byte{1}, StartInclude: true, EndInclude: true},
	}
	adjusted := AdjustBoundsForNonUnique(bounds)
	require.Len(t, adjusted, 1)
	// End should be extended with 0xff (modified in-place)
	assert.Equal(t, anyenc.Tuple{1, 0xff}, adjusted[0].End)
	assert.Equal(t, anyenc.Tuple{1}, adjusted[0].Start)
}

func TestTransformReverseBounds_PrefixStart(t *testing.T) {
	// A complete-value bound keeps the plain inverted End with its
	// inclusivity: continuations at tuple boundaries obey the docId-tag
	// invariant, and the downstream 0xFF pad handles them.
	v := anyenc.AppendAnyValue(nil, "a")
	bs := transformReverseBounds(query.Bounds{{Start: v, End: v, StartInclude: true, EndInclude: true}})
	require.Len(t, bs, 1)
	assert.Equal(t, anyenc.Tuple(invertBytes(v)), bs[0].End)
	assert.True(t, bs[0].EndInclude)

	// A mid-value prefix Start (bare type tag, the $type shape) maps to the
	// successor of the inverted prefix, exclusive — the only inclusive-End
	// form that admits keys whose inverted continuation byte is 0xFF.
	bs = transformReverseBounds(query.Bounds{{Start: []byte{0x0b}, End: []byte{0x0c}, StartInclude: true, EndInclude: false}})
	require.Len(t, bs, 1)
	assert.Equal(t, anyenc.Tuple{0xf5}, bs[0].End) // succ(^0x0b = 0xf4)
	assert.False(t, bs[0].EndInclude)
	// The bare-tag exclusive End maps the same way on the Start side:
	// succ(^0x0c = 0xf3) = 0xf4, inclusive — exactly the keys of tag 0x0b.
	assert.Equal(t, anyenc.Tuple{0xf4}, bs[0].Start)
	assert.True(t, bs[0].StartInclude)

	// The $regex shape, taken from the real emitter so this test pins what
	// Regexp.IndexBounds actually produces (prefix-successor exclusive End).
	rf := query.MustParseCondition(`{"name":{"$regex":"^foo"}}`)
	fwd := rf.IndexBounds("name", nil)
	require.Len(t, fwd, 1)
	pfx := append([]byte{0x03}, "foo"...)
	require.Equal(t, anyenc.Tuple(pfx), fwd[0].Start)
	require.False(t, fwd[0].EndInclude)
	bs = transformReverseBounds(fwd)
	require.Len(t, bs, 1)
	wantEnd := invertBytes(pfx)
	wantEnd[len(wantEnd)-1]++
	assert.Equal(t, anyenc.Tuple(wantEnd), bs[0].End)
	assert.False(t, bs[0].EndInclude)
}

func TestPrefixSuccessor(t *testing.T) {
	assert.Equal(t, []byte{0x02}, query.PrefixSuccessor([]byte{0x01, 0xff, 0xff}))
	assert.Equal(t, []byte{0xf5}, query.PrefixSuccessor([]byte{0xf4}))
	assert.Nil(t, query.PrefixSuccessor([]byte{0xff, 0xff}))
	assert.Nil(t, query.PrefixSuccessor(nil))
}

func TestSortCost(t *testing.T) {
	assert.Equal(t, 0.0, sortCost(0))
	assert.Equal(t, 0.0, sortCost(1))
	assert.True(t, sortCost(10) > 0)
	assert.True(t, sortCost(100) > sortCost(10))
}

// --- helpers ---

func mustParseBounds(field, jsonCond string) query.Bounds {
	cond := query.MustParseCondition(jsonCond)
	return cond.IndexBounds(field, nil)
}

func mustParseSort(fields ...string) query.Sort {
	args := make([]any, len(fields))
	for i, f := range fields {
		args[i] = f
	}
	s, err := query.ParseSort(args...)
	if err != nil {
		panic(err)
	}
	return s
}

// --- Coverage tests from filter_iter_coverage_test.go ---

// parseCountingFilter wraps a query.Filter and counts the number of Ok()
// evaluations. Used to assert that FilterIter evaluates the filter for every
// upstream hit (not only the accepted ones) — i.e. rejected hits force a
// Plan.DocParsed reset so the next hit re-parses.
type parseCountingFilter struct {
	inner query.Filter
	calls *int
}

func (f *parseCountingFilter) Ok(v *anyenc.Value, buf *syncpool.DocBuffer) bool {
	*f.calls++
	return f.inner.Ok(v, buf)
}

func (f *parseCountingFilter) IndexBounds(fieldName string, bs query.Bounds) query.Bounds {
	return f.inner.IndexBounds(fieldName, bs)
}

func (f *parseCountingFilter) String() string { return f.inner.String() }

// TestFilterIter_Coverage_DocParsedResetAfterRejection asserts the
// cache-invalidation contract at internal/qplanner/filter_iter.go:84-86.
//
// When FilterIter rejects a doc, it must clear Plan.DocParsed so the next
// upstream hit re-parses a fresh document. We use a counting upstream iter
// whose doc values are distinct for each hit; if the filter did not reset
// DocParsed on rejection, we would see the stale previous doc on the next
// evaluation. Instead, every hit reaches the filter exactly once with its
// own parsed doc — so the filter-evaluation count equals total upstream hits
// (not only accepted hits).
func TestFilterIter_Coverage_DocParsedResetAfterRejection(t *testing.T) {
	a := &anyenc.Arena{}

	// Construct 6 docs, half pass the filter (even status) and half fail (odd).
	// The filter is {"v": {"$gte": 0, "$lte": 9}} and {"keep": true}; we flip
	// "keep" on every other doc so exactly half are rejected.
	buildDoc := func(id string, keep bool) *anyenc.Value {
		d := a.NewObject()
		d.Set("id", a.NewString(id))
		d.Set("v", a.NewNumberInt(5))
		if keep {
			d.Set("keep", a.NewTrue())
		} else {
			d.Set("keep", a.NewFalse())
		}
		return d
	}

	// Filter selects {"keep": true}. Half of the hits will be rejected.
	baseFilter := query.MustParseCondition(`{"keep": true}`)
	callCount := 0
	pcf := &parseCountingFilter{inner: baseFilter, calls: &callCount}

	plan := &Plan{}
	// Build 6 hits; upstream (fakeIter) populates Plan.DocParsed with the
	// hit's doc — this is how FetchIter behaves in production.
	hits := []fakeHit{
		{key: []byte("k1"), docId: []byte("p1"), doc: buildDoc("p1", true)},  // accept
		{key: []byte("k2"), docId: []byte("p2"), doc: buildDoc("p2", false)}, // reject
		{key: []byte("k3"), docId: []byte("p3"), doc: buildDoc("p3", true)},  // accept
		{key: []byte("k4"), docId: []byte("p4"), doc: buildDoc("p4", false)}, // reject
		{key: []byte("k5"), docId: []byte("p5"), doc: buildDoc("p5", true)},  // accept
		{key: []byte("k6"), docId: []byte("p6"), doc: buildDoc("p6", false)}, // reject
	}
	upstream := &fakeIter{plan: plan, hits: hits}

	buf := &syncpool.DocBuffer{}
	it := &FilterIter{
		Source: upstream,
		Filter: pcf,
		Buf:    buf,
		Plan:   plan,
	}

	// Collect accepted docIds.
	var accepted []string
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		accepted = append(accepted, string(docId))
	}

	// Three accepts expected.
	assert.Equal(t, []string{"p1", "p3", "p5"}, accepted,
		"only {keep:true} docs must be emitted")

	// The filter must have been invoked once per upstream hit, not just for
	// accepted hits. If DocParsed were not cleared on rejection, the next
	// call would reuse the stale rejected doc and the count would be wrong.
	assert.Equal(t, len(hits), callCount,
		"filter must be evaluated for every hit (Plan.DocParsed reset after rejection)")

	// After the final rejection, Plan.DocParsed is expected to be nil
	// because filter_iter clears it on reject before asking upstream for
	// the next hit (which returns EOF).
	assert.Nil(t, plan.DocParsed,
		"DocParsed must be cleared after the final rejected hit")
}

// --- Coverage tests from verify_iter_coverage_test.go ---

// openBtreeForVerify opens a file-backed btree DB for tests that need a
// real ReadTx + Namespace. Returns the DB, a read transaction ready to use,
// and a namespace populated per the populate callback (which runs inside a
// separate write tx and is nil-safe for "leave it empty").
func openBtreeForVerify(t *testing.T, nsName string, populate func(tx *btree.WriteTx, ns *btree.Namespace)) (*btree.DB, *btree.ReadTx, *btree.Namespace) {
	t.Helper()
	dir := t.TempDir()
	db, err := btree.Open(filepath.Join(dir, "test.db"), btree.DefaultOptions())
	require.NoError(t, err)

	// Create the namespace in a write tx.
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := wtx.CreateNamespace(nsName)
	require.NoError(t, err)
	if populate != nil {
		populate(wtx, ns)
	}
	require.NoError(t, wtx.Commit())

	// Begin a read tx for VerifyIter.
	rtx, err := db.BeginRead()
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = rtx.Rollback()
		_ = db.Close()
	})

	return db, rtx, ns
}

// TestVerifyIter_Coverage_EmptyVerifyNamespace exercises the scenario where
// the sparse verification namespace exists but contains no entries — every
// candidate docId is rejected by Tx.Get and must be skipped, so the iterator
// yields nothing.
// Covers internal/qplanner/verify_iter.go:31-35.
func TestVerifyIter_Coverage_EmptyVerifyNamespace(t *testing.T) {
	_, rtx, verifyNs := openBtreeForVerify(t, "verify_empty", nil /* no entries */)

	// Upstream produces three candidate docIds; none exist in the verify ns.
	upstream := &fakeIter{
		hits: []fakeHit{
			{key: []byte("k1"), docId: []byte("doc1")},
			{key: []byte("k2"), docId: []byte("doc2")},
			{key: []byte("k3"), docId: []byte("doc3")},
		},
	}

	it := &VerifyIter{
		Source:   upstream,
		Tx:       rtx,
		VerifyNs: verifyNs,
		// Empty prefix simulates a "point lookup by docId" style verify key.
		Prefix: nil,
	}

	var got []string
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		got = append(got, string(docId))
	}

	assert.Empty(t, got,
		"empty verify namespace: every candidate must be skipped by VerifyIter")
}

// TestVerifyIter_Coverage_MissingEntriesSkipped exercises a mixed scenario
// where the verify namespace contains a subset of the docIds; the missing
// ones must be skipped, the present ones must be yielded in upstream order.
func TestVerifyIter_Coverage_MissingEntriesSkipped(t *testing.T) {
	_, rtx, verifyNs := openBtreeForVerify(t, "verify_mixed", func(tx *btree.WriteTx, ns *btree.Namespace) {
		// Only "doc2" is present in the verify namespace.
		require.NoError(t, tx.Put(ns, []byte("doc2"), []byte{}))
	})

	upstream := &fakeIter{
		hits: []fakeHit{
			{key: []byte("k1"), docId: []byte("doc1")}, // missing → skip
			{key: []byte("k2"), docId: []byte("doc2")}, // present → yield
			{key: []byte("k3"), docId: []byte("doc3")}, // missing → skip
		},
	}

	it := &VerifyIter{
		Source:   upstream,
		Tx:       rtx,
		VerifyNs: verifyNs,
		Prefix:   nil, // verify key == docId for this test
	}

	var got []string
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		got = append(got, string(docId))
	}
	assert.Equal(t, []string{"doc2"}, got,
		"only present docIds survive the verify filter")
}

// --- Coverage tests from planner_dedup_coverage_test.go ---

// TestSetPlanRef_Coverage_DedupChainPropagation asserts that setPlanRef walks
// a chain CanonicalKeyDedupIter → FilterIter → FetchIter → IndexIter and sets
// the Plan reference on every node that holds one.
// Covers internal/qplanner/planner.go:986-988 (and the setPlanRef walker
// that handles CanonicalKeyDedupIter by recursing into Source).
func TestSetPlanRef_Coverage_DedupChainPropagation(t *testing.T) {
	// Leaf: an IndexIter that doesn't hold a Plan reference (it's a cursor-
	// backed leaf).
	leaf := &IndexIter{
		Source:  nil, // unused — setPlanRef doesn't descend into Source
		IdxInfo: &IndexInfo{Name: "tags", FieldNames: []string{"tags"}, FieldPaths: [][]string{{"tags"}}},
		Bounds:  nil,
	}

	fetch := &FetchIter{
		Source: leaf,
		Buf:    &syncpool.DocBuffer{},
	}
	filter := &FilterIter{
		Source: fetch,
		Filter: query.MustParseCondition(`{"x": 1}`),
		Buf:    &syncpool.DocBuffer{},
	}
	dedup := &CanonicalKeyDedupIter{
		Source:    filter,
		Bounds:    nil,
		FieldPath: []string{"tags"},
	}

	// Precondition: none of the nodes have a Plan yet.
	require.Nil(t, dedup.Plan)
	require.Nil(t, filter.Plan)
	require.Nil(t, fetch.Plan)

	plan := &Plan{}
	setPlanRef(dedup, plan)

	assert.Same(t, plan, dedup.Plan, "CanonicalKeyDedupIter.Plan must be set")
	assert.Same(t, plan, filter.Plan, "FilterIter.Plan must be set")
	assert.Same(t, plan, fetch.Plan, "FetchIter.Plan must be set")
}

// (TestSetPlanRef_Coverage_SeenSetDedupChainPropagation removed: the
// compound multi-key dedup wrap was dropped from the planner pipeline.
// Plan-ref propagation through the remaining chain is covered by the
// CanonicalKey variant above and by the case branches in setPlanRef.)

// --- Coverage tests from limit_iter_coverage_test.go ---

// seqIter emits a fixed sequence of (key, docId) pairs built from integer ids.
// It is deliberately distinct from dedup_iter_test.go's fakeIter (which also
// mutates Plan.DocParsed) — LimitIter does not touch the Plan, so we keep this
// helper lean.
type seqIter struct {
	ids []int
	i   int
}

func (s *seqIter) Next() ([]byte, []byte, bool, error) {
	if s.i >= len(s.ids) {
		return nil, nil, false, nil
	}
	id := s.ids[s.i]
	s.i++
	b := []byte(fmt.Sprintf("%d", id))
	return b, b, false, nil
}

func (s *seqIter) Close()         {}
func (s *seqIter) String() string { return "seq" }

func drain(it *LimitIter) []string {
	var out []string
	for {
		_, docId, _, err := it.Next()
		if err != nil || docId == nil {
			break
		}
		out = append(out, string(docId))
	}
	return out
}

// TestLimitIter_Coverage_ZeroLimitPassesAll ensures Limit==0 is treated as
// "no limit" — the guard at limit_iter.go:27-29 must not fire when Limit is 0.
// We also compare against the unset-limit case (constructed without setting
// Limit) to pin the semantic equivalence required by MongoDB convention.
func TestLimitIter_Coverage_ZeroLimitPassesAll(t *testing.T) {
	ids := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}

