package qplanner

import (
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIndexSketch_Increment_DecrementEstimate covers Increment, Decrement,
// Estimate, EntryCount, and the Decrement underflow-clamp (returning early when
// old==0) at a single level.
func TestIndexSketch_Increment_DecrementEstimate(t *testing.T) {
	s := NewIndexSketch(DefaultSketchSize, 1)
	k := []byte("key-a")

	assert.Equal(t, uint64(0), s.Estimate(0, k))
	assert.Equal(t, uint64(0), s.EntryCount(0))
	s.Increment(0, k)
	s.Increment(0, k)
	assert.Equal(t, uint64(2), s.Estimate(0, k))
	assert.Equal(t, uint64(2), s.EntryCount(0))

	s.Decrement(0, k)
	assert.Equal(t, uint64(1), s.Estimate(0, k))
	assert.Equal(t, uint64(1), s.EntryCount(0))
	// Two more decrements drain the bucket; a third is a no-op (clamped at 0).
	s.Decrement(0, k)
	s.Decrement(0, k) // hits the `if old == 0 { return }` early exit
	assert.Equal(t, uint64(0), s.Estimate(0, k))
	assert.Equal(t, uint64(0), s.EntryCount(0))
}

// TestIndexSketch_LevelIsolation verifies that levels are collision-isolated: a
// flood of distinct values at the deep level never changes a shallow level's
// estimate for a value that was only inserted at the shallow level.
func TestIndexSketch_LevelIsolation(t *testing.T) {
	s := NewIndexSketch(64, 3)
	shallow := []byte("status=active")
	s.Increment(0, shallow)

	// Flood the deepest level with many distinct keys (far exceeding 64 buckets).
	for i := 0; i < 100000; i++ {
		s.Increment(2, []byte{byte(i), byte(i >> 8), byte(i >> 16)})
	}

	assert.Equal(t, uint64(1), s.Estimate(0, shallow),
		"deep-level flood must not pollute the shallow level")
	assert.Equal(t, uint64(1), s.EntryCount(0))
	assert.Equal(t, uint64(100000), s.EntryCount(2))
}

// TestIndexSketch_OutOfRangeLevel covers the validLevel guards.
func TestIndexSketch_OutOfRangeLevel(t *testing.T) {
	s := NewIndexSketch(16, 2)
	k := []byte("x")
	s.Increment(5, k) // ignored
	s.Decrement(5, k) // ignored
	assert.Equal(t, uint64(0), s.Estimate(5, k))
	assert.Equal(t, uint64(0), s.EntryCount(5))
	assert.Equal(t, uint64(0), s.Estimate(-1, k))
}

// TestIndexSketch_DocCount covers Increment/DecrementDocCount + GetDocCount
// including the underflow-clamp at old==0.
func TestIndexSketch_DocCount(t *testing.T) {
	s := NewIndexSketch(DefaultSketchSize, 2)
	assert.Equal(t, uint64(0), s.GetDocCount())
	s.IncrementDocCount()
	s.IncrementDocCount()
	assert.Equal(t, uint64(2), s.GetDocCount())
	s.DecrementDocCount()
	assert.Equal(t, uint64(1), s.GetDocCount())
	s.DecrementDocCount()
	s.DecrementDocCount() // underflow → clamped
	assert.Equal(t, uint64(0), s.GetDocCount())
}

// TestIndexSketch_MarshalUnmarshal covers V2 MarshalBinary / UnmarshalBinary
// round-trip across multiple levels, including levelTotals and docCount.
func TestIndexSketch_MarshalUnmarshal(t *testing.T) {
	s := NewIndexSketch(4, 3)
	s.Increment(0, []byte("a"))
	s.Increment(1, []byte("ab"))
	s.Increment(1, []byte("ab"))
	s.Increment(2, []byte("abc"))
