//go:build (linux || darwin) && (amd64 || arm64)

package btree

// Tests for the DMS first-attacher election in newPlatformShm (docs/btree/
// NOTES.md drift-2026-06-25-25, RESOLVED): the first process to attach a
// <db>-wal-shm takes the DMS byte exclusive and unconditionally resets the
// file to the 3-byte stump, so a crash-stale shm image can never be adopted;
// live attachers join shared and never touch the file; an opener observing a
// peer mid-election (DMS held exclusive) backs off instead of joining
// (unixLockSharedMemory, os_unix.c:4860-4913, 3.52.0).
//
// Lock-conflict simulation stubs the package-level sysFcntl: POSIX record
// locks never conflict within one process, so real cross-process contention
// on the DMS byte cannot be produced in-process. The stubs are global state —
// this package's tests do not use t.Parallel.

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// stubDMSFcntl installs a sysFcntl stub that calls fake for operations on the
// DMS byte and passes everything else to the real implementation. Restored on
// test cleanup.
func stubDMSFcntl(t *testing.T, fake func(real func(uintptr, int, *syscall.Flock_t) syscall.Errno, fd uintptr, cmd int, flock *syscall.Flock_t) (syscall.Errno, bool)) {
	t.Helper()
	prev := sysFcntl
	real := prev
	if real == nil {
		real = sysFcntlFlock
	}
	sysFcntl = func(fd uintptr, cmd int, flock *syscall.Flock_t) syscall.Errno {
		if flock != nil && flock.Start == shmDMSOffset {
			if errno, handled := fake(real, fd, cmd, flock); handled {
				return errno
			}
		}
		return real(fd, cmd, flock)
	}
	t.Cleanup(func() { sysFcntl = prev })
}

// writeGarbageShm writes a shmRegionSize file of 0xFF bytes — a stand-in for
// a crash-persisted stale shm image (any content works: the election resets
// the file without looking at it).
func writeGarbageShm(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, bytes.Repeat([]byte{0xFF}, shmRegionSize), 0666))
}

// TestDMSFirstAttacherTruncatesStaleShm is the core protocol regression: a
// pre-existing (crash-persisted) shm with Size() > 0 must be reset to the
// 3-byte stump by a first attacher. Pre-election code gated the truncate on
// Size() == 0 and adopted the stale file as-is.
func TestDMSFirstAttacherTruncatesStaleShm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-wal-shm")
	writeGarbageShm(t, path)

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.close(false) })

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, int64(3), info.Size(),
		"first attacher must unconditionally reset a stale shm to the 3-byte stump")

	// close(isLastClient=false) must not unlink — last-client detection
	// lives at the DB-file flock, not the DMS.
	require.NoError(t, s.close(false))
	_, err = os.Stat(path)
	require.NoError(t, err, "shm file must survive a non-last-client close")
}

// TestDMSNonFirstAttacherDoesNotTruncate: when the F_GETLK probe reports live
// shared holders (F_RDLCK), the opener joins without touching the file — a
// live process is maintaining the shm, and truncating it would SIGBUS peers'
// mappings.
func TestDMSNonFirstAttacherDoesNotTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x-wal-shm")
	writeGarbageShm(t, path)

	stubDMSFcntl(t, func(real func(uintptr, int, *syscall.Flock_t) syscall.Errno, fd uintptr, cmd int, flock *syscall.Flock_t) (syscall.Errno, bool) {
		if cmd == syscall.F_GETLK {
			flock.Type = syscall.F_RDLCK // fake live peers
			return 0, true
		}
		return 0, false // real F_SETLK (no in-process conflict → succeeds)
	})

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.close(false) })

	info, err := os.Stat(path)
	require.NoError(t, err)
