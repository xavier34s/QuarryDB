//go:build (linux || darwin) && (amd64 || arm64)

package btree

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	sysMmap   = syscall.Mmap
	sysMunmap = syscall.Munmap
	// sysFcntl, when set, stands in for the fcntl record-lock call (F_SETLK /
	// F_GETLK). The typed *Flock_t parameter lets tests stub lock conflicts
	// and probe responses (impossible with real fcntl intra-process, since
	// POSIX locks never conflict within one process); for F_GETLK the kernel
	// — or a stub — rewrites flock.Type with the answer. nil in production.
	sysFcntl func(fd uintptr, cmd int, flock *syscall.Flock_t) syscall.Errno
)

// fcntlFlock performs an fcntl record-lock call on flock, through sysFcntl
// when a test installed one. flock stays on the caller's stack, as
// unixShmSystemLock's struct flock does (os_unix.c:4710): the indirect stub
// call would make it escape, so that path works on a copy.
func fcntlFlock(fd uintptr, cmd int, flock *syscall.Flock_t) syscall.Errno {
	if sysFcntl != nil {
		stubbed := *flock
		errno := sysFcntl(fd, cmd, &stubbed)
		*flock = stubbed
		return errno
	}
	return sysFcntlFlock(fd, cmd, flock)
}

// sysFcntlFlock is the real fcntl record-lock call.
func sysFcntlFlock(fd uintptr, cmd int, flock *syscall.Flock_t) syscall.Errno {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, uintptr(cmd), uintptr(unsafe.Pointer(flock)))
	return errno
}

// hasMmapShm indicates this platform supports mmap-based shared memory
// for multi-process WAL coordination. When false, only heap SHM is
// available and InProcess mode is forced.
const hasMmapShm = true

// shmDMSOffset is the byte offset of the "dead man switch" (DMS) lock in the
// SHM file, matching SQLite's UNIX_SHM_DMS = UNIX_SHM_BASE+SQLITE_SHM_NLOCK =
// 128 (os_unix.c:4602-4603, 3.52.0). Each attached process holds a SHARED
// fcntl lock on this byte for the lifetime of the attachment (released when
// the shm fd closes, including on process death); the first attacher briefly
// holds it EXCLUSIVE during the open-time election that resets a stale shm
// (see newPlatformShm). Last-client detection at close does NOT use the DMS —
// it moved to the DB-file flock upgrade (pager.close); the DMS's remaining
// job is the first-attacher election.
//
// Byte 128 overlaps the nBackfillAttempted field of the mmap'd wal-index
// data (htNBackfillAttemptedOff, wal.go) — SQLite has the identical overlap.
// Advisory fcntl locks never touch file bytes, so this is inert.
const shmDMSOffset = 120 + int64(lockSlotCount) // right after the per-slot lock bytes

// mmapShm implements the shm interface using mmap on a .shm file.
// This enables multi-process access to the WAL index, matching SQLite's approach.
//
// In-process lock tracking: POSIX fcntl advisory locks are per-(process, inode),
// NOT per-file-descriptor or per-goroutine. Within a single process, a shared
// lock from one goroutine does not block an exclusive lock from another goroutine
// on the same file — fcntl silently "upgrades" the lock. This breaks checkpoint's
// reader-detection logic: the checkpoint acquires exclusive locks on reader slots
// to check if readers are active, but within the same process these locks always
// succeed regardless of active readers.
//
// To fix this, mmapShm maintains in-process lock counters (like SQLite's
// unixInodeInfo.aLock[] in os_unix.c) that track per-goroutine shared/exclusive
// state. The in-process layer provides correct intra-process lock semantics,
// while fcntl provides inter-process coordination.
type mmapShm struct {
	mu       sync.Mutex
	file     fileHandle
	path     string
	regions  [][]byte           // mmap'd regions (each exactly shmRegionSize bytes)
	baseMaps [][]byte           // underlying mmap'd backing maps, keyed by group-base region index; entries are nil except at group bases. close() munmaps these (one per real mmap), never the sub-region slices in regions.
	locks    [lockSlotCount]int // in-process lock state: 0=unlocked, >0=shared count, -1=exclusive
}

// shmRegionsPerMap mirrors SQLite's unixShmRegionPerMap() (os_unix.c:4797-4803).
// Each mmap must cover an integer multiple of the OS page size. When the page
// size is >= shmRegionSize (e.g. 64KB pages), a single mapping must span
// multiple shm regions so that every mmap offset stays page-aligned.
// On 4KB/16KB-page systems this returns 1, keeping behavior byte-identical.
func shmRegionsPerMap() int {
	pg := os.Getpagesize()
	if pg < shmRegionSize {
		return 1
	}
	return pg / shmRegionSize
}

// newPlatformShm creates or attaches the mmap-backed shm and runs SQLite's
// dead-man-switch (DMS) first-attacher election, mirroring unixLockSharedMemory
// (os_unix.c:4860-4913, 3.52.0):
//
//   - Probe the DMS byte with F_GETLK (os_unix.c:4876). Three-way branch:
//   - F_UNLCK (no holder): take the DMS EXCLUSIVE non-blocking
//     (os_unix.c:4893). Success proves no other process is attached, so any
//     existing shm content is cross-crash garbage — a *-shm that survived
//     power loss reflects the dead writer's in-memory view, not the on-disk
//     WAL, and adopting it can resurrect uncommitted frames or hide the
//     committed tail. UNCONDITIONALLY reset it to the 3-byte stump
//     (robust_ftruncate(hShm, 3), os_unix.c:4903), then downgrade to SHARED
//     (os_unix.c:4910-4913). POSIX F_SETLK conversion of a held lock is
//     atomic — there is no unlock window in which a raced peer could attach
//     between the truncate and the downgrade.
//   - F_RDLCK (live attachers): join with a SHARED lock and do not touch
//     the file — a live process is maintaining the shm.
//   - F_WRLCK (peer mid-election): back off and retry the whole probe.
//     NEVER fall back to the shared lock here: SQLite documents
//     (os_unix.c:4864-4871) that an earlier version did exactly that, and
//     if the exclusive holder dies just before truncating, the joiner
//     attaches an untruncated — possibly crash-corrupted — shm.
//
// The 3-byte stump is deliberately smaller than walIndexHdrSize (48); the
// first region() call re-grows the file with zero-fill, so readHeader's
// dual-copy compare (and the isInit/aCksum checks behind it) can never
// validate stale content, and recoverLocked rebuilds the wal-index from the
// authoritative WAL file.
//
// Retry policy: bounded 100×10ms in-open loop, mirroring pager.open's
// DB-flock retry; exhaustion wraps ErrBusy. (C surfaces SQLITE_BUSY to the
// caller instead — DRIFT below.) The exclusive window is microseconds
// (WRLCK → ftruncate → downgrade), so a single retry normally suffices.
//
// Intra-process safety: POSIX fcntl record locks are per-(process, inode). A
// second attachment in the SAME process would not conflict with our locks —
// its F_WRLCK would silently convert our F_RDLCK and truncate a LIVE shm.
// pager.open prevents that for the live file: it registers the DB in openDBs
// as soon as the DB fd is open and before the WAL open reaches here, so a
// same-process second open of that file is refused without
// opening this file — the analog of SQLite's per-inode unixShmNode singleton,
// which runs the election only for the first connection per inode
// (unixOpenSharedMemory, os_unix.c:4973). The sidecar paths are lexical, so a
// different inode at the live path (the DB renamed or replaced under its
// handle) still attaches here, as in SQLite (howtocorrupt.html §2.4).
// For the same reason, no code may open+close this *-shm path in a process
// that has it attached: closing ANY fd for the inode drops all of the
// process's record locks on it (the shm slot locks and the DMS byte).
//
// The pager.open caller holds a SHARED flock on the DB file before we are
// invoked. That flock is what serializes "last-client-unlink" vs. "new-
// opener-attach": any closer that could unlink our shm file must hold DB-file
// EXCLUSIVE, which means our pager's SHARED acquisition must have completed
// before that closer ever unlinked — so by the time we are here, the shm
// path→inode mapping is either fresh (closer already unlinked and we/peer
// created a new one) or stably attached. Either way the old inode-verify
// retry loop is obsolete — see docs/btree/NOTES.md §SHM open/
// close protocol drift.
//
// The election also excludes the mmap/ftruncate SIGBUS hazard: the truncate
// runs only when zero other processes hold the DMS, every attacher takes the
