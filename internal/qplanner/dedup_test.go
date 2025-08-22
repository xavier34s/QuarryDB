package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDocDedup_Accept_AllScalarBypass pins the zero-allocation path: a
// stream of multiKey=false entries never triggers map allocation.
func TestDocDedup_Accept_AllScalarBypass(t *testing.T) {
	var d DocDedup
	for _, id := range []string{"a", "b", "c", "a"} { // duplicate "a" too
		require.True(t, d.Accept([]byte(id), false),
			"multiKey=false must always Accept, regardless of repeats")
	}
	assert.Nil(t, d.seen,
		"map must remain nil for an all-scalar stream")
}

// TestDocDedup_Accept_LazyAllocOnFirstMultiKey pins that the map is
// allocated lazily only when the first multiKey=true entry arrives.
func TestDocDedup_Accept_LazyAllocOnFirstMultiKey(t *testing.T) {
	var d DocDedup
	require.True(t, d.Accept([]byte("a"), false))
	require.Nil(t, d.seen, "no map yet")

	require.True(t, d.Accept([]byte("b"), true),
		"first multiKey entry must Accept")
	require.NotNil(t, d.seen, "map must be allocated on first multiKey=true")
	assert.Len(t, d.seen, 1)
}

// TestDocDedup_Accept_DeduplicatesMultiKeyByDocId pins the dedup
// behaviour on multi-key entries: first sighting accepted, subsequent
// rejected.
func TestDocDedup_Accept_DeduplicatesMultiKeyByDocId(t *testing.T) {
	var d DocDedup
	assert.True(t, d.Accept([]byte("p1"), true))
	assert.True(t, d.Accept([]byte("p2"), true))
	assert.False(t, d.Accept([]byte("p1"), true), "p1 already seen")
	assert.False(t, d.Accept([]byte("p2"), true), "p2 already seen")
	assert.True(t, d.Accept([]byte("p3"), true))
	assert.Len(t, d.seen, 3)
}

// TestDocDedup_Accept_MixedStream pins the most subtle case: a stream
// where some entries are scalar and some are multi-key. Scalar entries
// bypass the map entirely; the map only contains multi-key docIds.
//
// Important invariant: a scalar entry asserts "this docId will not
// reappear in the rest of the stream". So the helper does NOT need to
// add scalar docIds to the seen map — they're trusted to be unique by
// the iterator that emitted them.
func TestDocDedup_Accept_MixedStream(t *testing.T) {
	var d DocDedup

	// Scalar p1: trusted unique, not added to seen.
	assert.True(t, d.Accept([]byte("p1"), false))
	assert.Nil(t, d.seen)

	// Multi-key p2: map allocated, p2 added.
	assert.True(t, d.Accept([]byte("p2"), true))
	assert.Len(t, d.seen, 1)

	// Multi-key p2 again: rejected.
	assert.False(t, d.Accept([]byte("p2"), true))
