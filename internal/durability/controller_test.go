package durability

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

type mockTracker struct {
	mu         sync.Mutex
	dirty      atomic.Bool
	dirtyCount atomic.Int32
	cleanCount atomic.Int32
}

func (m *mockTracker) OnOpen(ctx context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dirty.Load(), nil
}

func (m *mockTracker) MarkDirty() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirty.Store(true)
	m.dirtyCount.Add(1)
}

func (m *mockTracker) MarkClean() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dirty.Store(false)
	m.cleanCount.Add(1)
}

func (m *mockTracker) Close() error {
	return nil
}

func TestController_OnOpen(t *testing.T) {
	tracker := &mockTracker{}
	tracker.dirty.Store(true)
	controller := NewController(Options{
		Sentinel: tracker,
	})

	dirty, err := controller.OnOpen(context.Background())
	require.NoError(t, err)
	assert.True(t, dirty)
}

func TestController_StartStop(t *testing.T) {
	tracker := &mockTracker{}
	var flushCalled atomic.Bool

	controller := NewController(Options{
		AutoFlushEnable:    true,
		AutoFlushIdleAfter: 100 * time.Millisecond,
		Sentinel:           tracker,
		AcquireWrite: func(ctx context.Context, fn func(db *btree.DB) error) error {
			return fn(nil)
		},
		AutoFlushFunc: func(ctx context.Context, db *btree.DB) error {
			flushCalled.Store(true)
			return nil
		},
	})

	err := controller.Start()
	require.NoError(t, err)
	assert.Equal(t, int32(0), tracker.dirtyCount.Load(), "Should not mark dirty on Start()")

	err = controller.Start()
	assert.Error(t, err)

	err = controller.Stop()
	require.NoError(t, err)
	assert.False(t, flushCalled.Load())
