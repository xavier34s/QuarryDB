//go:build (linux || darwin) && (amd64 || arm64)

package btree

// A cross-process reader's SHM read-mark pins its snapshot: no checkpoint may
// backfill the DB file past any live reader's mark (wal.c:367-370 — a mark is
// written only under that slot's exclusive lock). This test pins a read tx in
// the parent, lets a child process checkpoint / commit / checkpoint across the
// pinned frame, and asserts three things the mark protocol guarantees:
//
//  1. the parent's SHM mark survives the child's checkpoints verbatim,
//  2. nBackfill never advances past the pinned mark,
//  3. the pinned read tx still observes its own snapshot generation — with a
//     clobbered mark, the second checkpoint backfills the child's newer
//     versions into the DB file and the reader's page lookups (bounded below
//     by nBackfill+1 > its maxFrame) fall through to the DB file, serving
//     future bytes.

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

// shmNBackfillAttemptedForTest reads nBackfillAttempted directly from SHM
// region 0 (there is no production single-word reader for it yet).
func shmNBackfillAttemptedForTest(wi *walIndex) uint32 {
	region, err := wi.shm.region(0, false)
	if err != nil {
		return 0
	}
	return atomic.LoadUint32((*uint32)(unsafe.Pointer(&region[htNBackfillAttemptedOff])))
}

const (
	mpMarkNumDocs = 8
	mpMarkValSize = 32 * 1024 // overflow-chain values, several pages per doc
)

func mpMarkOpts() Options {
	return Options{
		PageSize:              4096,
		CacheSize:             2000,
		InProcess:             false,
		DisableAutoCheckpoint: true, // the child's two explicit checkpoints are the only ones
	}
}

func TestMultiProcessCheckpointPreservesPeerReadMark(t *testing.T) {
	dbPath := os.Getenv("TEST_MPREADMARK_DB_PATH")
	if dbPath != "" {
		mpMarkCheckpointerChild(t, dbPath)
		return
	}
	if testing.Short() {
