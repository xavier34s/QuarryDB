package quarrydb

import (
	"errors"
	"math/bits"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
)

func TestFtsDocTable(t *testing.T) {
	tab := ftsGetDocTable()
	defer ftsPutDocTable(tab)

	// Insertion order defines the slots; a repeat returns the existing slot.
	for i := uint64(0); i < 5000; i++ {
		slot, inserted := tab.insert(i * 7)
		assert.True(t, inserted)
		assert.Equal(t, int(i), slot)
	}
	slot, inserted := tab.insert(21)
	assert.False(t, inserted)
	assert.Equal(t, 3, slot)
	assert.Equal(t, 5000, tab.len())
	for i := uint64(0); i < 5000; i++ {
		s, ok := tab.lookup(i * 7)
		require.True(t, ok, i)
		assert.Equal(t, int(i), s)
		assert.Equal(t, i*7, tab.ids[s])
	}
	_, ok := tab.lookup(1)
	assert.False(t, ok)

	// reset forgets everything in O(1) and keeps the (grown) arrays.
	tab.reset()
	assert.Equal(t, 0, tab.len())
	_, ok = tab.lookup(21)
	assert.False(t, ok)
	slot, inserted = tab.insert(21)
	assert.True(t, inserted)
	assert.Equal(t, 0, slot)
}

func TestFtsDocTable_GenerationWrap(t *testing.T) {
	tab := ftsGetDocTable()
	defer ftsPutDocTable(tab)
	tab.insert(5)
	tab.gen = ^uint32(0) // next reset wraps
	tab.reset()
	_, ok := tab.lookup(5)
	assert.False(t, ok, "a stale tag must not survive the wrap")
}

func TestCountCommonAndSearch(t *testing.T) {
	assert.Equal(t, uint32(0), countCommon(nil, []uint32{1}))
	assert.Equal(t, uint32(2), countCommon([]uint32{1, 3, 5, 9}, []uint32{3, 4, 9}))
	assert.Equal(t, uint32(1), countCommon([]uint32{7}, []uint32{1, 7}))
	i, ok := searchU32([]uint32{2, 4, 8}, 4)
	assert.True(t, ok)
	assert.Equal(t, 1, i)
	i, ok = searchU32([]uint32{2, 4, 8}, 5)
	assert.False(t, ok)
	assert.Equal(t, 2, i)
	_, ok = searchU32(nil, 0)
	assert.False(t, ok)
}

// TestFtsPositionsOf_FieldPartition pins the field attribution of positions:
// a document's positions are laid out field by field and the per-field TFs
// come in the same order, so the scope filter cuts the right runs without
// QuarryDBd field offsets.
