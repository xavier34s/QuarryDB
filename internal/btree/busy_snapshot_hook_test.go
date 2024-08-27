//go:build btreetesthooks

package btree

// ErrBusySnapshot fault-injection tests for the BeginWrite retry loop
// (db.go busySnapshotInnerRetries). Run with -tags btreetesthooks, which
// enables the forceBusySnapshotForTest hook in wal.beginWriteWithSnapshot.

import (
	"errors"
	"path/filepath"
	"testing"
)

// TestBeginWrite_SurfacesBusySnapshotAfterBoundedRetries ensures the
// internal retry budget is bounded and ErrBusySnapshot surfaces to the
// caller so the app can throttle or fail fast.
func TestBeginWrite_SurfacesBusySnapshotAfterBoundedRetries(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")

	db, err := Open(dbPath, Options{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	// Disable the busy handler so BeginWrite does not retry via backoff.
	db.pager.wal.busyHandler = nil
	// Force every write-snapshot check to return ErrBusySnapshot.
