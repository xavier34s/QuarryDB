//go:build !((linux || darwin) && (amd64 || arm64))

package btree

import (
	"fmt"
	"sync"
)

// hasMmapShm indicates this platform lacks mmap-based shared memory.
// Only heap SHM is available; InProcess mode is forced.
const hasMmapShm = false

// heapShm implements the shm interface using heap memory.
// This fallback supports only single-process access.
// Multi-process access requires platform-specific mmap implementation.
//
