package bitmap

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSet(t *testing.T) {
	var bitmap Bitmap256
	positions := []uint8{5, 65, 130, 195} // Positions that use all elements of the array

	for _, pos := range positions {
		bitmap = bitmap.Set(pos)
		assert.True(t, bitmap.Get(pos), "Expected bit %d to be set", pos)
	}
}

func TestClear(t *testing.T) {
	var bitmap Bitmap256
	positions := []uint8{5, 65, 130, 195} // Positions that use all elements of the array

	for _, pos := range positions {
		bitmap = bitmap.Set(pos)
	}
	for _, pos := range positions {
		bitmap = bitmap.Clear(pos)
		assert.False(t, bitmap.Get(pos), "Expected bit %d to be cleared", pos)
	}
}

func TestOr(t *testing.T) {
	var bitmap1 Bitmap256
	var bitmap2 Bitmap256

	positions1 := []uint8{5, 130}  // Use elements 0 and 2 of the array
	positions2 := []uint8{65, 195} // Use elements 1 and 3 of the array

	for _, pos := range positions1 {
		bitmap1 = bitmap1.Set(pos)
	}
	for _, pos := range positions2 {
		bitmap2 = bitmap2.Set(pos)
	}

	result := bitmap1.Or(bitmap2)

	for _, pos := range append(positions1, positions2...) {
		assert.True(t, result.Get(pos), "Expected bit %d to be set in result", pos)
	}
}

func TestGet(t *testing.T) {
	var bitmap Bitmap256
	positions := []uint8{5, 65, 130, 195} // Positions that use all elements of the array

	for _, pos := range positions {
		bitmap = bitmap.Set(pos)
		assert.True(t, bitmap.Get(pos), "Expected bit %d to be set", pos)
		assert.False(t, bitmap.Get(pos+1), "Expected bit %d to be not set", pos+1)
