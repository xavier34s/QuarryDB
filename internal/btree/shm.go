package btree

// shm defines the interface for shared memory used by the WAL index.
// The WAL index (equivalent to SQLite's .shm file) tracks which pages
// are stored in which WAL frames, enabling snapshot isolation for readers.
//
// Platform-specific implementations:
//   - Linux amd64: mmap-backed .shm file for multi-process access
//   - Other platforms: heap-backed fallback (single-process only)
//
// The shm is divided into fixed-size regions. Region 0 contains the
// WAL index header. Subsequent regions contain hash tables mapping
// page numbers to WAL frame positions.

import (
	"fmt"
	"sync"
)

const (
	// shmRegionSize is the size of each shared memory region (32 KB, matching SQLite).
	shmRegionSize = 32768

	// shmPageSize is the fixed page granularity SQLite uses when pre-touching
	// newly extended shm pages to force the OS to back them (avoiding SIGBUS).
	// SQLite hardcodes `static const int pgsz = 4096;` regardless of the actual
	// OS page size (os_unix.c:5175), so we match that constant exactly here.
	shmPageSize = 4096

	// shmHeaderOffset is the byte offset of the WAL index header in region 0.
	shmHeaderOffset = 0

	// shmHeaderSize is the size of the WAL index header (two copies for atomicity).
	shmHeaderSize = 136

	// shmMaxRegions is the maximum number of shm regions.
	shmMaxRegions = 32
)

// newHeapShm creates a heap-backed shm that uses only in-process locking.
// This is faster than mmap+fcntl but only supports single-process access.
func newHeapShm() shm {
	return &inProcessShm{
		regions: make([][]byte, 0, shmMaxRegions),
	}
}

// inProcessShm implements shm using heap memory with in-process locks only.
// No file I/O or syscalls are needed, making it much faster for single-process use.
type inProcessShm struct {
	mu      [lockSlotCount]shmLock
	regions [][]byte
	regMu   sync.Mutex
}

type shmLock struct {
	mu    sync.Mutex
	state int // 0=unlocked, >0=shared count, -1=exclusive
}

func (s *inProcessShm) region(index int, create bool) ([]byte, error) {
	s.regMu.Lock()
	defer s.regMu.Unlock()

	if index < len(s.regions) && s.regions[index] != nil {
		return s.regions[index], nil
	}
	if !create {
		return nil, fmt.Errorf("btree: shm region %d not available", index)
	}
