package qplanner

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// fakeIter is a minimal Iterator used to feed canned (key, docId) hits.
// It also emulates FetchIter's contract of populating Plan.DocParsed.
type fakeIter struct {
	hits []fakeHit
	i    int
	plan *Plan
}

type fakeHit struct {
	key   []byte
	docId []byte
	doc   *anyenc.Value
}

func (f *fakeIter) Next() ([]byte, []byte, bool, error) {
	if f.i >= len(f.hits) {
		return nil, nil, false, nil
	}
	h := f.hits[f.i]
	f.i++
	if f.plan != nil {
		f.plan.DocParsed = h.doc
	}
	// Simulate IndexIter behaviour: most CanonicalKeyDedupIter test inputs
	// represent multi-key index entries, so return multiKey=true. Tests
	// that need multiKey=false can swap in a fakeIter variant.
	return h.key, h.docId, true, nil
}

func (f *fakeIter) Close()         {}
func (f *fakeIter) String() string { return "fake" }

// encodeKey encodes a single scalar anyenc value as an index-key prefix +
// a raw docId suffix, matching the layout produced by IndexIter for a
// single-field index.
func encodeKey(val *anyenc.Value, docId string) []byte {
	out := val.MarshalTo(nil)
	return append(out, []byte(docId)...)
}

func TestCanonicalKeyDedupIter_SingleDocMultipleMatches(t *testing.T) {
	a := &anyenc.Arena{}
	arr := a.NewArray()
	arr.SetArrayItem(0, a.NewString("ai"))
	arr.SetArrayItem(1, a.NewString("theory"))
	arr.SetArrayItem(2, a.NewString("philosophy"))
	doc := a.NewObject()
	doc.Set("id", a.NewString("p1"))
	doc.Set("tags", arr)

	k1 := encodeKey(a.NewString("ai"), "p1")
	k2 := encodeKey(a.NewString("theory"), "p1")

	bs := query.Bounds{
		{Start: a.NewString("ai").MarshalTo(nil), End: a.NewString("ai").MarshalTo(nil), StartInclude: true, EndInclude: true},
		{Start: a.NewString("theory").MarshalTo(nil), End: a.NewString("theory").MarshalTo(nil), StartInclude: true, EndInclude: true},
	}

	plan := &Plan{}
	upstream := &fakeIter{
		plan: plan,
		hits: []fakeHit{
			{key: k1, docId: []byte("p1"), doc: doc},
			{key: k2, docId: []byte("p1"), doc: doc},
		},
	}

	it := &CanonicalKeyDedupIter{
		Source:    upstream,
		Plan:      plan,
		Bounds:    scanPad(bs),
		FieldPath: []string{"tags"},
	}

	var got [][]byte
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		got = append(got, append([]byte(nil), docId...))
	}
	assert.Equal(t, [][]byte{[]byte("p1")}, got,
		"doc p1 must be emitted exactly once (at the canonical 'ai' hit)")
}

func TestCanonicalKeyDedupIter_ReverseScan(t *testing.T) {
	a := &anyenc.Arena{}
	arr := a.NewArray()
	arr.SetArrayItem(0, a.NewString("ai"))
	arr.SetArrayItem(1, a.NewString("theory"))
	doc := a.NewObject()
	doc.Set("id", a.NewString("p1"))
	doc.Set("tags", arr)

	k2 := encodeKey(a.NewString("theory"), "p1")
	k1 := encodeKey(a.NewString("ai"), "p1")

	bs := query.Bounds{
		{Start: a.NewString("ai").MarshalTo(nil), End: a.NewString("ai").MarshalTo(nil), StartInclude: true, EndInclude: true},
		{Start: a.NewString("theory").MarshalTo(nil), End: a.NewString("theory").MarshalTo(nil), StartInclude: true, EndInclude: true},
	}

	plan := &Plan{}
	// Reverse scan order: theory first, ai second.
	upstream := &fakeIter{
		plan: plan,
		hits: []fakeHit{
			{key: k2, docId: []byte("p1"), doc: doc},
			{key: k1, docId: []byte("p1"), doc: doc},
		},
	}

	it := &CanonicalKeyDedupIter{
		Source: upstream, Plan: plan, Bounds: scanPad(bs),
		FieldPath: []string{"tags"}, Reverse: true,
	}

	var got [][]byte
	for {
		_, docId, _, err := it.Next()
		require.NoError(t, err)
		if docId == nil {
			break
		}
		got = append(got, append([]byte(nil), docId...))
	}
	assert.Equal(t, [][]byte{[]byte("p1")}, got,
		"reverse scan: emit at 'theory' (max), skip 'ai'")
}

func TestCanonicalKeyDedupIter_ScalarPassthrough(t *testing.T) {
	a := &anyenc.Arena{}
	doc := a.NewObject()
	doc.Set("id", a.NewString("p1"))
	doc.Set("status", a.NewString("draft")) // scalar, not array
	k := encodeKey(a.NewString("draft"), "p1")

	plan := &Plan{}
	upstream := &fakeIter{plan: plan, hits: []fakeHit{
		{key: k, docId: []byte("p1"), doc: doc},
	}}
	it := &CanonicalKeyDedupIter{
		Source: upstream, Plan: plan,
		FieldPath: []string{"status"},
	}

	_, docId, _, err := it.Next()
	require.NoError(t, err)
	assert.Equal(t, []byte("p1"), docId, "scalar field: always emit")

	_, docId2, _, err := it.Next()
	require.NoError(t, err)
	assert.Nil(t, docId2)
}

func TestCanonicalKeyDedupIter_RangeBounds(t *testing.T) {
	a := &anyenc.Arena{}
	arr := a.NewArray()
	arr.SetArrayItem(0, a.NewString("a"))
	arr.SetArrayItem(1, a.NewString("b"))
	arr.SetArrayItem(2, a.NewString("c"))
	doc := a.NewObject()
	doc.Set("id", a.NewString("p1"))
	doc.Set("tags", arr)

	// $gte "a", $lte "c" — single inclusive range hitting all three tags.
	bs := query.Bounds{{
		Start:        a.NewString("a").MarshalTo(nil),
		End:          a.NewString("c").MarshalTo(nil),
		StartInclude: true, EndInclude: true,
	}}

	plan := &Plan{}
	upstream := &fakeIter{plan: plan, hits: []fakeHit{
		{key: encodeKey(a.NewString("a"), "p1"), docId: []byte("p1"), doc: doc},
		{key: encodeKey(a.NewString("b"), "p1"), docId: []byte("p1"), doc: doc},
		{key: encodeKey(a.NewString("c"), "p1"), docId: []byte("p1"), doc: doc},
