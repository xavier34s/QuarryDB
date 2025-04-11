//go:build unix

package btree

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

func inProcessOpts() Options {
	opts := DefaultOptions()
	opts.InProcess = true
	return opts
}

// TestInProcess_CrossProcessLockRejected is the canonical regression: a
// file-backed in-process DB uses heap-backed (process-local) SHM and is NOT
// multi-process safe, so a second process opening the same file must be rejected
// with ErrInProcessLocked — not silently allowed to corrupt via a separate heap
// SHM. We simulate "another process" with an independent fd holding an exclusive
// flock (flock treats separate file descriptions as separate holders, even in
// the same process). Pre-fix, in-process mode skipped DB-file locking entirely,
// so this Open SUCCEEDED (the bug); with the fix it returns ErrInProcessLocked.
func TestInProcess_CrossProcessLockRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ip.db")

	// Materialize a real DB, then close it (releases its lock + openDBs entry).
	db, err := testOpen(t, path, inProcessOpts())
	require.NoError(t, err)
	require.NoError(t, db.Close())

	// "Another process" grabs the exclusive lock on the file.
	peer, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer peer.Close()
	require.NoError(t, syscall.Flock(int(peer.Fd()), syscall.LOCK_EX|syscall.LOCK_NB),
		"peer should acquire exclusive lock on the closed DB")

	// Opening in-process now must fail with the clear cross-process error.
	_, err = testOpen(t, path, inProcessOpts())
	require.ErrorIs(t, err, ErrInProcessLocked)

	// And it must NOT be misreported as the same-process error.
	require.NotErrorIs(t, err, ErrDatabaseOpen)
}

// TestInProcess_SameProcessDoubleOpenRejected: a second open of the same
// in-process DB within this process is rejected with the established
// ErrDatabaseOpen (the openDBs guard), distinct from the cross-process error.
func TestInProcess_SameProcessDoubleOpenRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ip.db")

	db1, err := testOpen(t, path, inProcessOpts())
	require.NoError(t, err)
	defer db1.Close()

	_, err = testOpen(t, path, inProcessOpts())
	require.ErrorIs(t, err, ErrDatabaseOpen)
	require.NotErrorIs(t, err, ErrInProcessLocked)
}

