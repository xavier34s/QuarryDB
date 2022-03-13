package query

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestParseSort(t *testing.T) {
	t.Run("asc string", func(t *testing.T) {
		s, err := ParseSort("a.c", "-b")
		require.NoError(t, err)
		require.NotNil(t, s)
		ss := s.(Sorts)
		require.Len(t, ss, 2)
		assert.False(t, ss[0].(*SortField).Reverse)
		assert.Equal(t, []string{"a", "c"}, ss[0].(*SortField).Path)
		assert.True(t, ss[1].(*SortField).Reverse)
		assert.Equal(t, []string{"b"}, ss[1].(*SortField).Path)
	})
	t.Run("custom", func(t *testing.T) {
		s, err := ParseSort(&SortField{Path: []string{"a"}})
		require.NoError(t, err)
		require.NotNil(t, s)
	})
}

func TestSortField_AppendKey(t *testing.T) {
	t.Run("asc", func(t *testing.T) {
		s := MustParseSort("a")
		k := s.AppendKey(nil, anyenc.MustParseJson(`{"a":123}`))
		k = s.AppendKey(k, anyenc.MustParseJson(`{"a":321}`))
		assert.Equal(t, "123/321", anyenc.Tuple(k).String())
	})
	t.Run("desc", func(t *testing.T) {
		s := MustParseSort("-a")
		k1 := s.AppendKey(nil, anyenc.MustParseJson(`{"a":123}`))
		k2 := s.AppendKey(nil, anyenc.MustParseJson(`{"a":321}`))
		assert.Equal(t, 1, bytes.Compare(k1, k2))
	})
}

// Array-valued sort fields use Mongo semantics: the sort key is the MINIMUM
// element ascending / MAXIMUM element descending, independent of any query
// predicate. Empty arrays keep their whole-array encoding; missing fields
// keep TypeNull.
func TestSortField_AppendKey_ArrayElements(t *testing.T) {
	key := func(spec string, doc string) []byte {
		return MustParseSort(spec).AppendKey(nil, anyenc.MustParseJson(doc))
	}

	t.Run("asc uses min element", func(t *testing.T) {
		assert.Equal(t, key("a", `{"a":1}`), key("a", `{"a":[5,1,3]}`))
	})
	t.Run("desc uses max element", func(t *testing.T) {
		assert.Equal(t, key("-a", `{"a":5}`), key("-a", `{"a":[5,1,3]}`))
	})
	t.Run("asc orders arrays by their minima", func(t *testing.T) {
		lo := key("a", `{"a":[9,0]}`)
		hi := key("a", `{"a":[1,2]}`)
		assert.Equal(t, -1, bytes.Compare(lo, hi), "min 0 sorts before min 1")
