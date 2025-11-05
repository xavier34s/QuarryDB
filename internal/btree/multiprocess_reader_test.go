//go:build (linux || darwin) && (amd64 || arm64)

package btree

// Reproduces the "btree: database is corrupt" error reported when one OS
// process writes large documents to a collection while a second process
// (e.g. the CLI) periodically runs read-only full scans (collection.Stats).
//
// Writer process: commits a few ~100KB values per transaction in a loop with
// a low auto-checkpoint threshold, so the WAL is frequently backfilled and
// RESTARTed (frame numbers recycle).
//
// Reader process (this test's parent): loops BeginRead + full cursor scan +
// NamespaceSize, holding a persistent reader page cache between transactions,
// exactly like a long-lived CLI connection.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const mpReaderNumDocs = 3

func TestMultiProcessReaderScanCorruption(t *testing.T) {
	dbPath := os.Getenv("TEST_MPREADER_DB_PATH")
	if dbPath != "" {
		mpReaderWriterChild(t, dbPath)
		return
	}
	if testing.Short() {
		t.Skip("multi-process test skipped in -short mode")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	// Reader uses defaults comparable to the CLI: file-backed SHM,
	// persistent per-connection cache.
	opts := Options{
		PageSize:  4096,
		CacheSize: 2000,
		InProcess: false,
	}

	db, err := testOpen(t, path, opts)
	require.NoError(t, err)
	defer db.Close()

	// Seed the namespace so the child can GetNamespace it.
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("docs")
