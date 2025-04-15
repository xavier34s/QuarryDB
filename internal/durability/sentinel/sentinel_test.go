package sentinel

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSentinelTracker_OnOpen(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	sentinelPath := dbPath + lockFileSuffix

	tracker := New(dbPath)
	ctx := context.Background()

	dirty, err := tracker.OnOpen(ctx)
	require.NoError(t, err)
	assert.False(t, dirty, "should not be dirty when sentinel doesn't exist")

	file, err := os.Create(sentinelPath)
	require.NoError(t, err)
	file.Close()

	dirty, err = tracker.OnOpen(ctx)
	require.NoError(t, err)
	assert.True(t, dirty, "should be dirty when sentinel exists")

	os.Remove(sentinelPath)
}

func TestSentinelTracker_MarkDirty(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	sentinelPath := dbPath + lockFileSuffix

	tracker := New(dbPath)

