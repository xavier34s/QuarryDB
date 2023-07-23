//go:build (linux || darwin) && (amd64 || arm64)

package btree

// This test verifies that the multi-process WAL write safety fix works:
// BUSY_SNAPSHOT check + WAL state re-sync ensures that writes from multiple
// OS processes all survive correctly.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMultiProcessWALCorruption verifies that when two OS processes open
// the same database file (InProcess=false), writes from both processes
// are correctly preserved thanks to the BUSY_SNAPSHOT check and WAL state
// re-sync in beginWrite.
//
// Timeline:
//  1. Process A opens DB, writes "parent-1", commits  → WAL frames 1..N
//  2. Process B opens DB, writes "child-1/2", commits → WAL frames N+1..M
//  3. Process A writes "parent-2", commits — beginWrite re-syncs WAL state
//     from SHM so frames chain correctly after M
//  4. On reopen + WAL recovery, all data survives
func TestMultiProcessWALCorruption(t *testing.T) {
	dbPath := os.Getenv("TEST_MULTIPROCESS_DB_PATH")
	if dbPath != "" {
		// === CHILD PROCESS ===
		multiProcessChild(t, dbPath)
		return
	}

	// === PARENT PROCESS ===
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	opts := Options{
		PageSize:              4096,
		CacheSize:             100,
		InProcess:             false,
		DisableAutoCheckpoint: true,
	}

	// Step 1: Open DB, write initial data
	db, err := testOpen(t, path, opts)
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("parent-1"), []byte("value-parent-1")))
