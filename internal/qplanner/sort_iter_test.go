package qplanner

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestSortIter_TopK_Heap exercises the heap path (TopK > 0) in SortIter
// including the replace-root branch at sort_iter.go:126-130 when a new entry
// is smaller than the current max-heap root. Input order 05,04,03,02,01
// ensures the heap fills with the three largest first (05,04,03), then both
// 02 and 01 trigger the replace-root branch.
func TestSortIter_TopK_Heap(t *testing.T) {
	db, ns := coverageBtree(t, "sort_topk",
		[]string{"05", "04", "03", "02", "01"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	plan := &Plan{}
	// Upstream yields docIds in insertion order. Wrap in a fakeIter that
	// sets plan.DocParsed for each hit so SortIter reuses it.
	arena := &anyenc.Arena{}
	makeHit := func(id string) fakeHit {
		o := arena.NewObject()
		o.Set("id", arena.NewString(id))
		return fakeHit{docId: anyenc.AppendAnyValue(nil, id), doc: o}
	}
	source := &fakeIter{
		plan: plan,
		hits: []fakeHit{makeHit("05"), makeHit("04"), makeHit("03"), makeHit("02"), makeHit("01")},
	}

	sort, err := query.ParseSort("id")
	require.NoError(t, err)

	it := &SortIter{
		Source: source,
		Data:   &CursorSource{Tx: rtx, Ns: ns},
		Sorter: sort,
		Buf:    buf,
		Plan:   plan,
		TopK:   3, // keep smallest 3
	}
	defer it.Close()

	var got []string
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		// DocParsed is cleared by SortIter; fetch via data cursor manually
		// by looking at the docId bytes.
		got = append(got, string(anyenc.MustParse(docId).GetStringBytes()))
	}
	// TopK=3 ascending → smallest 3 ids.
	assert.Equal(t, []string{"01", "02", "03"}, got)
}

// TestSortIter_FallbackFetch covers collectAndSort's branch where Plan.DocParsed
// is nil on some iterations, forcing a data-cursor fetch (sort_iter.go:100-112).
func TestSortIter_FallbackFetch(t *testing.T) {
	db, ns := coverageBtree(t, "sort_fallback",
		[]string{"a", "b", "c"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	plan := &Plan{}
	// fakeIter WITHOUT per-hit doc → Plan.DocParsed stays nil, forcing the
	// fallback fetch inside collectAndSort.
	source := &fakeIter{
		plan: plan,
		hits: []fakeHit{
			{docId: anyenc.AppendAnyValue(nil, "a")},
			{docId: anyenc.AppendAnyValue(nil, "b")},
			{docId: anyenc.AppendAnyValue(nil, "c")},
		},
	}

	sort, err := query.ParseSort("id")
	require.NoError(t, err)

	it := &SortIter{
		Source: source,
		Data:   &CursorSource{Tx: rtx, Ns: ns},
