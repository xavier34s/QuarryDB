//go:build unix

package btree

import (
	"errors"
	"fmt"
	"syscall"
)

// DB-file lock protocol
// =====================
//
// SQLite's WAL-mode close protocol (wal.c:2487-2551 sqlite3WalClose) acquires
// an EXCLUSIVE fcntl lock on the database file before unlinking the shm.
// New openers take SHARED on the DB file first, which blocks against the
// closer's EXCLUSIVE — serializing "last-client-unlink" vs. "new-opener-
// attach" at the DB-file lock level.
//
// quarrydb used to handle this via SHM dead-man-switch (DMS) alone, which
// left a narrow orphan-inode window (see docs/btree/NOTES.md §SHM open/close protocol
// drift). This file adopts SQLite's approach — adapted to use BSD flock
// (whole-file, per-file-description) instead of byte-range fcntl. flock
// semantics dodge POSIX fcntl's "close any fd releases all locks on inode"
// gotcha when two goroutines in the same process open the same DB path.
//
// Simplified state machine (vs. SQLite's 5-state NO/SHARED/RESERVED/PENDING/
// EXCLUSIVE): WAL mode only needs NO / SHARED / EXCLUSIVE. RESERVED and
// PENDING exist in SQLite to support rollback-journal mode and don't apply
// here.

// acquireSharedDBLock takes a non-blocking shared flock on fd. Returns
// ErrBusy if another process holds exclusive on the same file.
func acquireSharedDBLock(fd fileHandle) error {
	return flockNB(fd, syscall.LOCK_SH)
}

// acquireExclusiveDBLock takes a non-blocking EXCLUSIVE flock on fd, held for
// the pager's lifetime (released when the fd is closed). Returns ErrBusy if any
// other open file description — in this process or another — already holds a
// lock on the file. Used by in-process mode (heap-backed SHM is process-local,
