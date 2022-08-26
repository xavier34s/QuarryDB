package qplanner

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestFetchIter_Next_SkipsMissingDocId covers the ErrKeyNotFound swallow at
// fetch_iter.go:52-55 and the happy path that parses and caches DocParsed.
func TestFetchIter_Next_SkipsMissingDocId(t *testing.T) {
	db, ns := coverageBtree(t, "data_fetch", []string{"a", "b", "c"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	data := &CursorSource{Tx: rtx, Ns: ns}

	a := &anyenc.Arena{}
	_ = a
	makeHit := func(id string) fakeHit {
		return fakeHit{docId: anyenc.AppendAnyValue(nil, id)}
	}

	// Feed three docIds; "missing" is NOT in the btree so FetchIter should skip it.
	source := &fakeIter{
		hits: []fakeHit{
			makeHit("a"),
			makeHit("missing"), // ErrKeyNotFound swallow arm
			makeHit("b"),
		},
	}

	plan := &Plan{}
	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	it := &FetchIter{
		Source: source,
		Data:   data,
		Buf:    buf,
		Plan:   plan,
