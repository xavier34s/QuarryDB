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
