//go:build (linux || darwin) && (amd64 || arm64)

package btree

// Real cross-process tests for the DMS first-attacher election in
// newPlatformShm (re-exec pattern, like multiprocess_test.go). The in-process
// shm_dms_test.go variants stub the fcntl probe; these run the genuine
// per-(process,inode) POSIX lock protocol across OS processes.

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

var dmsMPOpts = Options{
	PageSize:              4096,
	CacheSize:             100,
	InProcess:             false,
	DisableAutoCheckpoint: true,
}

// TestMultiProcessDMSLiveAttachDoesNotTruncate: a second process attaching to
// a LIVE database must lose the election (the parent holds the DMS shared),
// join as a non-first attacher, and leave the shm intact — an erroneous
// truncate would destroy the live wal-index under the parent's mapping.
//
// Timeline:
//  1. Parent opens the DB (holds DMS SHARED for the attachment's lifetime),
//     commits rows, keeps the DB open.
//  2. Child opens the same DB: its F_GETLK probe reports F_RDLCK → join
//     branch. It verifies the parent's rows (a truncated shm would have
//     wiped the wal-index the frames are resolved through), writes one row,
//     exits.
//  3. Parent verifies the shm was never reset (size still > 3), reads the
//     child's row, and commits again over the intact index.
func TestMultiProcessDMSLiveAttachDoesNotTruncate(t *testing.T) {
	if dbPath := os.Getenv("TEST_DMS_LIVE_DB_PATH"); dbPath != "" {
		// === CHILD ===
		db, err := testOpen(t, dbPath, dmsMPOpts)
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		require.Equal(t, 20, countKeys(t, db, "t1"),
			"child must see the parent's committed rows through the live shm")

		wtx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := wtx.GetNamespace("t1")
		require.NoError(t, err)
		require.NoError(t, wtx.Put(ns, []byte("child-row"), []byte("from-child")))
		wtx.MarkDataChanged()
		require.NoError(t, wtx.Commit())
