package qplanner

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// TestIndexFilterIter_MatchesKey covers matchesKey for: all filters match,
// one filter mismatches, and a filter whose FieldIdx is past the tuple
// (FieldBytes returns error → returns false).
func TestIndexFilterIter_MatchesKey(t *testing.T) {
	a := &anyenc.Arena{}
	// Build a two-field tuple: "hello" | 42
	var key anyenc.Tuple
	key = key.Append(a.NewString("hello"))
	key = key.Append(a.NewNumberInt(42))

	// Take the encoded bytes of the second field.
	f1Bytes, err := key.FieldBytes(1)
	require.NoError(t, err)
	f0Bytes, err := key.FieldBytes(0)
	require.NoError(t, err)

	t.Run("all_match", func(t *testing.T) {
		it := &IndexFilterIter{
			Filters: []IndexFieldFilter{
				{FieldIdx: 0, MatchValue: f0Bytes},
				{FieldIdx: 1, MatchValue: f1Bytes},
			},
		}
		assert.True(t, it.matchesKey(key))
	})
	t.Run("value_mismatch", func(t *testing.T) {
		it := &IndexFilterIter{
			Filters: []IndexFieldFilter{
				{FieldIdx: 1, MatchValue: []byte{0xff, 0xff, 0xff}}, // wrong
			},
		}
		assert.False(t, it.matchesKey(key))
	})
	t.Run("out_of_range_field", func(t *testing.T) {
