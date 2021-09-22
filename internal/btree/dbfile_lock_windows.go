//go:build windows

package btree

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

// On Windows, mmap-backed WAL-index SHM is unavailable, so quarrydb forces
// InProcess=true for file-backed databases (db.go via hasMmapShm=false). The
// multi-process SHARED-lock protocol is therefore never exercised on Windows:
// acquireSharedDBLock / tryUpgradeDBLockExclusive / downgradeDBLockToShared are
// no-op stubs that must compile but never run.
//
// acquireExclusiveDBLock IS used: in-process mode is single-process only (heap
// SHM is process-local), so on open it takes a non-blocking, whole-file
