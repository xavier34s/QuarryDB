package test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// doc with vector + a couple scalar fields for filter/sort tests.
func vecDocFull(id int, vec []float32, lang, name string) string {
	parts := make([]string, len(vec))
	for i, f := range vec {
		parts[i] = fmt.Sprintf("%g", f)
	}
	return fmt.Sprintf(`{"id":%d,"v":[%s],"lang":%q,"name":%q}`, id, strings.Join(parts, ","), lang, name)
}

func setupPipeline(t *testing.T, n, dim int) (quarrydb.Collection, [][]float32) {
	t.Helper()
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "docs")
	require.NoError(t, err)
	require.NoError(t, coll.CreateIndex(ctx, quarrydb.IndexInfo{
		Name: "emb", Kind: quarrydb.IndexKindVector,
		Vector: &quarrydb.VectorParams{Field: "v", Dim: dim, Metric: quarrydb.VectorL2, EfSearch: 64},
	}))
	vecs := vrand(n, dim, 7)
	for i, vc := range vecs {
		lang := "en"
		if i%2 == 1 {
			lang = "fr"
		}
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(vecDocFull(i, vc, lang, fmt.Sprintf("name%04d", i)))))
	}
	return coll, vecs
}

func vqJSON(vec []float32) string {
	parts := make([]string, len(vec))
	for i, f := range vec {
		parts[i] = fmt.Sprintf("%g", f)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// vknnJSON renders the $knn clause value: {"$knn":{"$query":[...],"$k":k}}.
// ef<=0 omits $ef (the index default applies).
func vknnJSON(vec []float32, k, ef int) string {
	if ef > 0 {
		return fmt.Sprintf(`{"$knn":{"$query":%s,"$k":%d,"$ef":%d}}`, vqJSON(vec), k, ef)
	}
	return fmt.Sprintf(`{"$knn":{"$query":%s,"$k":%d}}`, vqJSON(vec), k)
}

// TestPipeline_Minimum: Find({"v":{"$knn":..}}).Iter() — implicit distance order + Distance().
func TestPipeline_Minimum(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 800, dim)

	iter, err := coll.Find(fmt.Sprintf(`{"v":%s}`, vknnJSON(vecs[42], 64, 0))).Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()

	var (
		count    int
		prevDist float32 = -1
		topDocId []byte
	)
	for iter.Next() {
		d, derr := iter.Doc()
		require.NoError(t, derr)
		dist := iter.Distance()
		// distances must be non-decreasing (implicit _distance asc sort)
		assert.GreaterOrEqual(t, dist, prevDist, "results not in distance order")
		prevDist = dist
		if count == 0 {
			topDocId = d.Value().Get("id").MarshalTo(nil)
		}
		count++
	}
	require.NoError(t, iter.Err())
	require.Greater(t, count, 0)
	// nearest neighbour of vecs[42] is doc 42 itself (distance ~0)
	want := anyenc.MustParseJson(`42`).MarshalTo(nil)
	assert.Equal(t, want, topDocId, "closest doc should be the self-vector")
}

// TestPipeline_DistanceFilterAndSort: _distance threshold + explicit multi-key sort.
func TestPipeline_DistanceFilterAndSort(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 800, dim)

	const thr = 1.5
	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"_distance":{"$lt":%g}}`, vknnJSON(vecs[100], 64, 0), thr)).
		Sort("_distance", "name").Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()

	var count int
	var prev float32 = -1
	for iter.Next() {
		dist := iter.Distance()
		assert.Less(t, dist, float32(thr), "result violates _distance < threshold")
		assert.GreaterOrEqual(t, dist, prev, "not sorted by _distance")
		prev = dist
		_, derr := iter.Doc()
		require.NoError(t, derr)
		count++
	}
	require.NoError(t, iter.Err())
	require.Greater(t, count, 0)
}

// TestPipeline_AdditionalFilter: a normal field filter combined with the vector clause.
func TestPipeline_AdditionalFilter(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 800, dim)

	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"lang":"en"}`, vknnJSON(vecs[10], 32, 0))).Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()

	var count int
	for iter.Next() {
		d, derr := iter.Doc()
		require.NoError(t, derr)
		assert.Equal(t, "en", string(d.Value().Get("lang").GetStringBytes()), "additional filter not applied")
		count++
	}
	require.NoError(t, iter.Err())
	require.Greater(t, count, 0)
}

// setupPipelineEf is like setupPipeline but with a small index EfSearch so
// over-fetch behaviour is observable.
func setupPipelineEf(t *testing.T, n, dim, efSearch int) (quarrydb.Collection, [][]float32) {
	t.Helper()
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "docs")
	require.NoError(t, err)
	require.NoError(t, coll.CreateIndex(ctx, quarrydb.IndexInfo{
		Name: "emb", Kind: quarrydb.IndexKindVector,
		Vector: &quarrydb.VectorParams{Field: "v", Dim: dim, Metric: quarrydb.VectorL2, EfSearch: efSearch},
	}))
	vecs := vrand(n, dim, 7)
	for i, vc := range vecs {
		lang := "en"
		if i%2 == 1 {
			lang = "fr"
		}
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(vecDocFull(i, vc, lang, fmt.Sprintf("name%04d", i)))))
	}
	return coll, vecs
}

// TestPipeline_OverFetch: a filtered $knn fills $k because the auto ef
// over-fetches candidates (ef = k×factor), even though the index's own
// EfSearch is small.
func TestPipeline_OverFetch(t *testing.T) {
	const (
		dim      = 16
		efSearch = 16 // small: k alone (30) would not yield 30 en survivors
		limit    = 30 // $k
	)
	coll, vecs := setupPipelineEf(t, 1000, dim, efSearch)

	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"lang":"en"}`, vknnJSON(vecs[0], limit, 0))).Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()
	var count int
	for iter.Next() {
		d, derr := iter.Doc()
		require.NoError(t, derr)
		require.Equal(t, "en", string(d.Value().Get("lang").GetStringBytes()))
		count++
	}
	require.NoError(t, iter.Err())
	assert.Equal(t, limit, count, "over-fetch should fill $k despite a selective filter")
}

// TestPipeline_ExplicitEf: an explicit $ef bounds the candidate set — it
// disables the auto ×10 residual over-fetch, so a selective residual
// under-fills $k (the documented escape valve is raising $ef).
func TestPipeline_ExplicitEf(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipelineEf(t, 1000, dim, 64)

	const k = 30
	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"lang":"en"}`, vknnJSON(vecs[0], k, k))).Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()
	var count int
	for iter.Next() {
		count++
	}
	require.NoError(t, iter.Err())
	assert.Less(t, count, k, "an explicit $ef == $k must not over-fetch: ~half the candidates are filtered out")
	assert.Greater(t, count, 0)
}

// TestPipeline_Errors: malformed vector queries return errors instead of
// silently degrading to a literal filter or matching everything.
func TestPipeline_Errors(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 100, dim) // field "v", dim 16

	knn := func(k int) string { return vknnJSON(vecs[0], k, 0) } // dim-16 query
	cases := []struct {
		name   string
		find   string
		sort   []any
		wantIs error
	}{
		{"legacy bare-array ANN clause", fmt.Sprintf(`{"v":%s}`, vqJSON(vecs[0])), nil, quarrydb.ErrLegacyVectorClause},
		{"legacy clause under $or", fmt.Sprintf(`{"$or":[{"v":%s},{"id":1}]}`, vqJSON(vecs[0])), nil, quarrydb.ErrLegacyVectorClause},
		{"wrong-dim $query", `{"v":{"$knn":{"$query":[1,2,3],"$k":5}}}`, nil, quarrydb.ErrInvalidVectorQuery},
		{"$knn on unindexed field", fmt.Sprintf(`{"nosuch":%s}`, knn(5)), nil, quarrydb.ErrNoVectorIndex},
		{"$index naming no index", `{"v":{"$knn":{"$query":[1,2,3],"$k":5,"$index":"bogus"}}}`, nil, quarrydb.ErrNoVectorIndex},
		{"$knn under $or", fmt.Sprintf(`{"$or":[{"v":%s},{"id":1}]}`, knn(5)), nil, quarrydb.ErrKnnBadPlacement},
		{"$knn under $nor", fmt.Sprintf(`{"$nor":[{"v":%s}]}`, knn(5)), nil, quarrydb.ErrKnnBadPlacement},
		{"two $knn clauses", fmt.Sprintf(`{"$and":[{"v":%s},{"v":%s}]}`, knn(5), knn(5)), nil, quarrydb.ErrMultipleVectorClauses},
		{"$knn with $text", fmt.Sprintf(`{"v":%s,"$text":{"$search":"x"}}`, knn(5)), nil, quarrydb.ErrKnnWithText},
		{"_distance filter w/o $knn", `{"_distance":{"$lt":1.0}}`, nil, quarrydb.ErrDistanceWithoutVector},
		{"_distance filter w/o $knn, inside $or", `{"$or":[{"_distance":{"$lt":1.0}},{"id":1}]}`, nil, quarrydb.ErrDistanceWithoutVector},
		{"_distance sort w/o $knn", `{"id":{"$gt":5}}`, []any{"-_distance"}, quarrydb.ErrDistanceWithoutVector},
		{"_distance sort, no filter", ``, []any{"_distance"}, quarrydb.ErrDistanceWithoutVector},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var fq quarrydb.Query
			if tc.find == "" {
				fq = coll.Find(nil)
			} else {
				fq = coll.Find(tc.find)
			}
			if tc.sort != nil {
				fq = fq.Sort(tc.sort...)
			}
			_, err := fq.Iter(ctx)
			require.ErrorIs(t, err, tc.wantIs)
		})
	}

	// sanity: a valid $knn query (optionally with _distance) does NOT error
	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"_distance":{"$lt":2.0}}`, knn(10))).
		Sort("-_distance").Iter(ctx)
	require.NoError(t, err)
	require.NoError(t, iter.Close())

	// Non-$knn predicates on a vector-indexed field are ORDINARY filters on
	// every verb — the rule, not the exception (programmatic consumers depend
	// on it: {"v":{"$exists":true}}.Count decides index builds downstream).
	for _, legal := range []string{
		`{"v":"hello"}`,          // non-array literal
		`{"v":[1,2,3]}`,          // wrong-dim array: not the ANN shape
		`{"v":{"$exists":true}}`, // predicate op
		`{"v":{"$size":16}}`,
	} {
		t.Run("legal literal "+legal, func(t *testing.T) {
			it, lerr := coll.Find(legal).Iter(ctx)
			require.NoError(t, lerr)
			require.NoError(t, it.Close())
			_, cerr := coll.Find(legal).Count(ctx)
			require.NoError(t, cerr)
		})
	}
}

// TestPipeline_Limit: limit applies over the distance-ordered results.
func TestPipeline_Limit(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 800, dim)

	iter, err := coll.Find(fmt.Sprintf(`{"v":%s}`, vknnJSON(vecs[5], 10, 0))).Limit(10).Iter(ctx)
	require.NoError(t, err)
	defer iter.Close()
	var count int
	for iter.Next() {
		count++
	}
	require.NoError(t, iter.Err())
	assert.LessOrEqual(t, count, 10)
	assert.Greater(t, count, 0)
}

// TestPipeline_Offset: Offset pages the distance-ordered ANN results. The
// candidate list is sized for Offset+Limit, so a later page still fills and its
// window matches the corresponding slice of the full ranking (C2).
func TestPipeline_Offset(t *testing.T) {
	const dim = 16
	coll, vecs := setupPipeline(t, 800, dim)
	qv := vknnJSON(vecs[5], 20, 0)

	collect := func(query quarrydb.Query) []string {
		iter, err := query.Iter(ctx)
		require.NoError(t, err)
		defer iter.Close()
		var (
			ids  []string
			prev float32 = -1
		)
		for iter.Next() {
			d, derr := iter.Doc()
			require.NoError(t, derr)
			dist := iter.Distance()
			assert.GreaterOrEqual(t, dist, prev, "results not in distance order")
			prev = dist
			ids = append(ids, string(d.Value().Get("id").MarshalTo(nil)))
		}
		require.NoError(t, iter.Err())
		return ids
	}

	full := collect(coll.Find(fmt.Sprintf(`{"v":%s}`, qv)).Limit(20))
	require.Len(t, full, 20)

	page2 := collect(coll.Find(fmt.Sprintf(`{"v":%s}`, qv)).Limit(10).Offset(10))
	require.Len(t, page2, 10, "offset page must still fill")
	assert.Equal(t, full[10:20], page2, "offset window must match the full-ranking slice")
}

// clusteredVecsAS draws n vectors from `centers` Gaussian clusters — realistic
// embedding-like structure (uniform-random vectors are near-equidistant in high
// dim and intrinsically hard for any ANN index).
func clusteredVecsAS(n, dim, centers int, seed int64) [][]float32 {
	rng := rand.New(rand.NewSource(seed))
	cs := make([][]float32, centers)
	for c := range cs {
		v := make([]float32, dim)
		for d := range v {
			v[d] = rng.Float32()*2 - 1
		}
		cs[c] = v
	}
	out := make([][]float32, n)
	for i := range out {
		base := cs[rng.Intn(centers)]
		v := make([]float32, dim)
		for d := range v {
			v[d] = base[d] + float32(rng.NormFloat64())*0.1
		}
		out[i] = v
	}
	return out
}

// TestVectorMode_IVFSQ_FilterUpdateDelete covers a residual metadata filter plus
// update/delete maintenance on the IVF index.
func TestVectorMode_IVFSQ_FilterUpdateDelete(t *testing.T) {
	const (
		n   = 2000
		dim = 24
	)
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "docs")
	require.NoError(t, err)
	vecs := clusteredVecsAS(n, dim, 40, 13)
	makeIVFSQIndex(t, coll, vecs, dim)

	// Residual filter: vector clause + id predicate. Every returned doc must satisfy
	// the predicate.
	iter, err := coll.Find(fmt.Sprintf(`{"v":%s,"id":{"$lt":100}}`, vknnJSON(vecs[5], 10, 0))).Iter(ctx)
	require.NoError(t, err)
	cnt := 0
	for iter.Next() {
		doc, derr := iter.Doc()
		require.NoError(t, derr)
		require.Less(t, doc.Value().GetInt("id"), 100, "residual filter must hold")
		cnt++
	}
	require.NoError(t, iter.Close())
	assert.Positive(t, cnt)

	// Update doc 5's vector to be near doc 1900's cluster; querying with the new
	// vector must now return doc 5.
	newVec := vecs[1900]
	require.NoError(t, coll.UpsertOne(ctx, anyenc.MustParseJson(vecDocJSON(5, newVec))))
	hits, err := vsearch(coll, "v", newVec, 3, 0)
	require.NoError(t, err)
	found := false
	for _, h := range hits {
		if string(h.DocId) == string(idBytesOf(5)) {
			found = true
		}
	}
	assert.True(t, found, "updated vector must be findable at its new location")

	// Delete doc 5; it must no longer be returned for that vector.
	require.NoError(t, coll.DeleteId(ctx, 5))
	hits, err = vsearch(coll, "v", newVec, 5, 0)
	require.NoError(t, err)
	for _, h := range hits {
		assert.NotEqual(t, string(idBytesOf(5)), string(h.DocId), "deleted doc must not be returned")
	}
}

// driftedRecall builds an IVF index (with the given CompactRatio) on cluster A,
// then batch-inserts a far-shifted cluster B and returns recall on B. With
// auto-rebuild enabled (ratio>0) the post-insert maybeAutoCompactVectors re-trains
// the centroids to cover B.
func driftedRecall(t *testing.T, collName string, compactRatio float64) float64 {
	return driftedRecallMode(t, collName, compactRatio, false)
}

func driftedRecallMode(t *testing.T, collName string, compactRatio float64, manual bool) float64 {
	const (
		dim = 24
		nA  = 2000
		nB  = 2000
		k   = 10
	)
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, collName)
	require.NoError(t, err)

	A := clusteredVecsAS(nA, dim, 40, 1)
	for i, v := range A {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(vecDocJSON(i, v))))
	}
	require.NoError(t, coll.CreateIndex(ctx, quarrydb.IndexInfo{
		Name: "emb", Kind: quarrydb.IndexKindVector,
		Vector: &quarrydb.VectorParams{Field: "v", Dim: dim, Metric: quarrydb.VectorL2, Mode: quarrydb.VectorModeIVFSQ,
			NProbe: 16, CompactRatio: compactRatio},
	}))

	// Far-shifted cluster B, inserted as one batch (one self-contained write → at
	// most one auto-rebuild afterwards).
	B := make([][]float32, nB)
	Bdocs := make([]*anyenc.Value, nB)
	for i := range B {
		src := clusteredVecsAS(nB, dim, 40, 2)[i]
		v := make([]float32, dim)
		for d := range v {
			v[d] = src[d] + 6
		}
		B[i] = v
		Bdocs[i] = anyenc.MustParseJson(vecDocJSON(nA+i, v))
	}
	require.NoError(t, coll.Insert(ctx, Bdocs...))

	if manual {
		require.NoError(t, coll.CompactVectorIndex(ctx, "emb"))
	}

	all := append(append([][]float32{}, A...), B...)
	var recall float64
	for _, q := range B[:50] {
		truth := bruteIDs(all, q, k)
		hh, err := vsearch(coll, "v", q, k, 0)
		require.NoError(t, err)
		hit := 0
		for _, h := range hh {
			if truth[string(h.DocId)] {
				hit++
			}
		}
		recall += float64(hit) / float64(k)
	}
	return recall / 50
}

// TestVectorMode_IVFSQ_AutoRebuild runs the CompactRatio drift trigger: inserting
// a distribution the build-time centroids don't cover auto-rebuilds the index
// (when CompactRatio>0) through the public write path, and the rebuilt index
// answers correctly. Stale centroids cost IVF-SQ scan balance rather than recall
// (every probed record is scored exactly), so the frozen index is the floor the
// rebuilt one must hold, not a loss it must recover.
func TestVectorMode_IVFSQ_AutoRebuild(t *testing.T) {
	frozen := driftedRecall(t, "frozen", 0)     // no auto-rebuild
	rebuilt := driftedRecall(t, "rebuilt", 0.5) // auto-rebuild on drift ≥ 0.5
	t.Logf("recall on drifted cluster: frozen=%.3f, auto-rebuilt=%.3f", frozen, rebuilt)
	assert.GreaterOrEqual(t, rebuilt, frozen, "auto-rebuild must not cost recall")
	assert.GreaterOrEqual(t, rebuilt, 0.85, "rebuilt index covers the new distribution")
}

// makeIVFSQIndex inserts vecs, then creates an IVF-SQ index (int8 full vectors per
// cell, scanned directly). IVF trains from existing documents, so it is created
// after the inserts.
func makeIVFSQIndex(t *testing.T, coll quarrydb.Collection, vecs [][]float32, dim int) {
	t.Helper()
	for i, vc := range vecs {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(vecDocJSON(i, vc))))
	}
	require.NoError(t, coll.CreateIndex(ctx, quarrydb.IndexInfo{
		Name: "emb",
		Kind: quarrydb.IndexKindVector,
		Vector: &quarrydb.VectorParams{
