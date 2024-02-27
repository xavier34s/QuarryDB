package btree

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	stderrors "errors"
	"fmt"
	mrand "math/rand"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestOverflowSavepointCorruption exercises savepoint rollback/release with
// overflow-sized values to reproduce zero-content overflow pages
// after a clean commit. This test:
// 1. Inserts/updates/deletes keys with values large enough to trigger overflow
// 2. Uses savepoints with rollback and release
// 3. Verifies ALL data integrity after every commit
// 4. Enables debugOverflowReadErrors to catch silent readOverflowChainAt failures
func TestOverflowSavepointCorruption(t *testing.T) {
	// Enable debug panic on overflow read errors in collectLeafCells
	debugOverflowReadErrors.Store(1)
	defer debugOverflowReadErrors.Store(0)

	seeds := []int64{42, 12345, 55443322, 88776655, 99887766, 31337, 77777, 111222}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			testOverflowSavepointWithSeed(t, seed)
		})
	}
}

// TestOverflowSavepointDeepNesting exercises deeply nested savepoints with
// overflow-sized values, mimicking the crash test pattern where each executeOp
// creates its own savepoint (up to 3 levels deep).
func TestOverflowSavepointDeepNesting(t *testing.T) {
	debugOverflowReadErrors.Store(1)
	defer debugOverflowReadErrors.Store(0)

	seeds := []int64{42, 12345, 55443322, 88776655, 99887766, 31337}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			testOverflowDeepNesting(t, seed)
		})
	}
}

// TestOverflowSavepointConcurrent adds concurrent readers and background
// checkpoints to the overflow savepoint test.
func TestOverflowSavepointConcurrent(t *testing.T) {
	debugOverflowReadErrors.Store(1)
	defer debugOverflowReadErrors.Store(0)

	seeds := []int64{42, 12345, 55443322, 88776655}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed_%d", seed), func(t *testing.T) {
			testOverflowSavepointConcurrent(t, seed)
		})
	}
}

func testOverflowDeepNesting(t *testing.T, seed int64) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := testOpen(t, dbPath, Options{PageSize: 4096})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("docs")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	rng := mrand.New(mrand.NewSource(seed))
	expected := make(map[string][]byte)
	maxDocs := 30

	for txIdx := 0; txIdx < 100; txIdx++ {
		tx, err := db.BeginWrite()
		require.NoError(t, err)

		ns, err := db.getNamespaceLocked("docs")
		require.NoError(t, err)

		expectedSnap := snapshotMap(expected)

		// Level 0: outer operations
		doOps(t, tx, ns, rng, expected, maxDocs, 1+rng.Intn(3))

		// Level 1: savepoint
		sp0, err := tx.Savepoint()
		require.NoError(t, err)
		expectedAtSp0 := snapshotMap(expected)

		doOps(t, tx, ns, rng, expected, maxDocs, 1+rng.Intn(5))

		// Level 2: nested savepoint
		sp1, err := tx.Savepoint()
		require.NoError(t, err)
		expectedAtSp1 := snapshotMap(expected)

		doOps(t, tx, ns, rng, expected, maxDocs, 1+rng.Intn(5))

		// Level 3: deeply nested savepoint (mimics executeOp creating savepoint)
		sp2, err := tx.Savepoint()
		require.NoError(t, err)
		expectedAtSp2 := snapshotMap(expected)

		doOps(t, tx, ns, rng, expected, maxDocs, 1+rng.Intn(3))

		// Unwind from deepest to shallowest
		if rng.Float64() < 0.4 {
			require.NoError(t, tx.RollbackToSavepoint(sp2))
			expected = expectedAtSp2
		} else {
			require.NoError(t, tx.ReleaseSavepoint(sp2))
