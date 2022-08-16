//go:build (linux || darwin) && (amd64 || arm64)

package btree

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestDBMmap_DisabledUsesReadAt verifies that with MmapSize=0 the
// reader reports disabled. readDBPage falls through to ReadAt.
func TestDBMmap_DisabledUsesReadAt(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")
	db, err := Open(dbPath, Options{MmapSize: 0})
	require.NoError(t, err)
	defer db.Close()

	if db.pager.dbMmap.enabled() {
		t.Fatal("MmapSize=0 should leave dbMmap disabled")
	}
}

// TestDBMmap_EnabledSmallDB verifies the mapping is populated on demand
// after a read when MmapSize > DB size.
func TestDBMmap_EnabledSmallDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")
	db, err := Open(dbPath, Options{MmapSize: 16 << 20}) // 16 MiB
	require.NoError(t, err)
	defer db.Close()

	// Drive a write + checkpoint so there's something in the DB file.
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("ns")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))

	// Force a read that exercises readDBPage.
	tx2, err := db.BeginRead()
	require.NoError(t, err)
	require.NoError(t, tx2.Rollback())

	// The mapping should be populated after at least one readDBPage hit.
	db.pager.dbMmap.mu.RLock()
	regionLen := len(db.pager.dbMmap.region)
	db.pager.dbMmap.mu.RUnlock()
	if regionLen == 0 {
		t.Fatal("mapping should be populated after a readDBPage call")
	}
}

// TestDBMmap_GrowRemapsAndReadsCorrect writes enough pages to force a
// remap past the initial small cap, then reads back and verifies no
// error. Coverage: miss-then-remap path in readDBPage.
func TestDBMmap_GrowRemapsAndReadsCorrect(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "t.db")
