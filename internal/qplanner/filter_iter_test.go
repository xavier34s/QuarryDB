package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestFilterIter_RejectsNonMatching covers filter_iter.go:80-86 — when
// Filter.Ok returns false, the iterator advances without yielding and clears
// DocParsed cache. Also covers the ErrKeyNotFound swallow at 55-57.
func TestFilterIter_RejectsNonMatching(t *testing.T) {
	db, ns := coverageBtree(t, "filter_reject", []string{"a", "b", "missing", "c"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	// Feed IDs a, b, nonexistent, c. "nonexistent" hits the ErrKeyNotFound
	// swallow; the filter {"id":"a"} rejects b and c.
	//
	// In production, an upstream FetchIter populates Plan.DocParsed per-iteration,
	// so FilterIter's reuse branch at filter_iter.go:48 is safe. Here we pass
	// nil Plan to force a fresh fetch on every iteration — this exercises the
	// non-reuse branch at filter_iter.go:51-68 and the ErrKeyNotFound swallow.
	source := &fakeIter{
		hits: []fakeHit{
			{docId: anyenc.AppendAnyValue(nil, "a")},
			{docId: anyenc.AppendAnyValue(nil, "b")},
			{docId: anyenc.AppendAnyValue(nil, "nonexistent")},
			{docId: anyenc.AppendAnyValue(nil, "c")},
		},
	}
	it := &FilterIter{
		Source: source,
		Data:   &CursorSource{Tx: rtx, Ns: ns},
		Filter: query.MustParseCondition(`{"id":"a"}`),
		Buf:    buf,
		// Plan: nil → filter-reject branch must NOT try to cache DocParsed
	}

	var matched int
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		matched++
	}
	assert.Equal(t, 1, matched, "only the 'a' doc must pass the filter")
}

