package btree

// Reproducer for writer cache staleness after CheckpointRestart.
//
// Root cause: the checkpoint goroutine modifies w.header.salt1/salt2 and
// w.nFrame directly on the shared wal struct (via doResetWAL → writeHeader).
// When the writer calls beginWrite(), it compares the SHM header against
// these already-updated values → stateChanged=false → writerCache not cleared.

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testVal(t *testing.T, size int) []byte {
	t.Helper()
	val := make([]byte, size)
	_, err := rand.Read(val)
	require.NoError(t, err)
	copy(val, []byte(fmt.Sprintf("v-%d-%d-", size, time.Now().UnixNano())))
	return val
}

// TestWriterCacheStaleAfterWALReset reproduces the stale writerCache bug.
// Concurrent readers + checkpoint cycling causes WAL reset without cache
// invalidation, leading to data corruption.
func TestWriterCacheStaleAfterWALReset(t *testing.T) {
	for trial := 0; trial < 3; trial++ {
		func() {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "test.db")
			db, err := testOpen(t, dbPath, Options{PageSize: 4096, InProcess: true})
			require.NoError(t, err)
			defer db.Close()
			db.pager.wal.busyHandler = DefaultBusyTimeout(200 * time.Millisecond)

			// Create namespace
			tx, err := db.BeginWrite()
			require.NoError(t, err)
			_, err = tx.CreateNamespace("test")
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
