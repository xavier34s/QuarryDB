package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestFullScanIter_String_Variants covers every permutation of the four
// descriptor arms: base, reverse, idBounds, offset, filter.
func TestFullScanIter_String_Variants(t *testing.T) {
	t.Run("base", func(t *testing.T) {
		it := &FullScanIter{}
		assert.Equal(t, "FullScan", it.String())
	})
	t.Run("reverse", func(t *testing.T) {
		it := &FullScanIter{Reverse: true}
		assert.Contains(t, it.String(), "(reverse)")
	})
	t.Run("with_bounds", func(t *testing.T) {
		b := query.Bound{Start: []byte{1}, End: []byte{2}}
		it := &FullScanIter{IDBounds: query.Bounds{b}}
		assert.Contains(t, it.String(), "idBounds=")
	})
	t.Run("with_offset", func(t *testing.T) {
		it := &FullScanIter{Offset: 7}
		assert.Contains(t, it.String(), "skip=7")
	})
	t.Run("with_filter", func(t *testing.T) {
		it := &FullScanIter{Filter: query.All{}}
		assert.Contains(t, it.String(), "(filtered)")
	})
}

// TestFullScanIter_DocValueRawValue pins FullScanIter.DocValue and
// FullScanIter.RawValue under a real cursor.
func TestFullScanIter_DocValueRawValue(t *testing.T) {
	db, ns := coverageBtree(t, "fs_docvalue", []string{"a"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	it := &FullScanIter{
		Source: &CursorSource{Tx: rtx, Ns: ns},
		Buf:    buf,
	}
	defer it.Close()

	// Advance the cursor by calling Next once.
	_, docId, _, err := it.Next()
	require.NoError(t, err)
	require.NotNil(t, docId)

	raw, err := it.RawValue()
	require.NoError(t, err)
	require.NotEmpty(t, raw)
	// Parse raw bytes independently and assert id=="a".
	decoded, perr := anyenc.Parse(raw)
	require.NoError(t, perr)
	assert.Equal(t, "a", string(decoded.Get("id").GetStringBytes()),
		"RawValue bytes must decode to the doc with id=a")

	val, err := it.DocValue()
	require.NoError(t, err)
	assert.Equal(t, []byte("a"), val.Get("id").GetStringBytes())
}

// TestFullScanIter_WithBounds_Forward exercises FullScanIter with idBounds.
func TestFullScanIter_WithBounds_Forward(t *testing.T) {
	db, ns := coverageBtree(t, "fs_fwd_bounds",
		[]string{"a", "b", "c", "d", "e"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	sp := syncpool.NewSyncPool(1024)
	buf := sp.GetDocBuf()
	defer sp.ReleaseDocBuf(buf)

	bounds := query.Bounds{
		{Start: anyenc.AppendAnyValue(nil, "b"),
			End:          anyenc.AppendAnyValue(nil, "d"),
			StartInclude: true, EndInclude: true},
	}
	it := &FullScanIter{
		Source:   &CursorSource{Tx: rtx, Ns: ns},
		Buf:      buf,
		IDBounds: bounds,
	}
	defer it.Close()
	var got []string
	for {
		_, docId, _, err := it.Next()
