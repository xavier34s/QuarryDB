package btree

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShmHashTableBasic(t *testing.T) {
	wi, err := newWalIndex("", true) // in-process shm
	require.NoError(t, err)
	defer wi.close(false)

	// Write some page→frame mappings
	mustShmHashWrite(t, wi, 10, 1)
	mustShmHashWrite(t, wi, 20, 2)
	mustShmHashWrite(t, wi, 30, 3)

	// Look them up via shm
	assert.Equal(t, uint32(1), mustShmHashGet(t, wi, 10, 10, 1))
	assert.Equal(t, uint32(2), mustShmHashGet(t, wi, 20, 10, 1))
	assert.Equal(t, uint32(3), mustShmHashGet(t, wi, 30, 10, 1))

	// Non-existent page
	assert.Equal(t, uint32(0), mustShmHashGet(t, wi, 99, 10, 1))

	// maxFrame limit: frame 3 is invisible when maxFrame=2
	assert.Equal(t, uint32(0), mustShmHashGet(t, wi, 30, 2, 1))
	assert.Equal(t, uint32(2), mustShmHashGet(t, wi, 20, 2, 1))
}

func TestShmHashTableOverwrite(t *testing.T) {
	wi, err := newWalIndex("", true)
	require.NoError(t, err)
	defer wi.close(false)

	// Page 10 written at frame 1, then overwritten at frame 5
	mustShmHashWrite(t, wi, 10, 1)
	mustShmHashWrite(t, wi, 10, 5)

	// Should find the latest frame
	assert.Equal(t, uint32(5), mustShmHashGet(t, wi, 10, 10, 1))

	// With maxFrame=3, should find frame 1
	assert.Equal(t, uint32(1), mustShmHashGet(t, wi, 10, 3, 1))
}

func TestShmHashTableCollision(t *testing.T) {
	wi, err := newWalIndex("", true)
	require.NoError(t, err)
	defer wi.close(false)

	// Insert many pages to force hash collisions
	for i := uint32(1); i <= 1000; i++ {
		mustShmHashWrite(t, wi, i*100, i)
	}

	// All should be findable
	for i := uint32(1); i <= 1000; i++ {
		got := mustShmHashGet(t, wi, i*100, 1000, 1)
		assert.Equal(t, i, got, "page %d", i*100)
	}
}
