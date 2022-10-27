package btree

// WAL (Write-Ahead Log) implementation modeled after SQLite's wal.c.
//
// WAL file format:
//
//	WAL Header (32 bytes):
//	  Offset  Size  Description
//	  0       4     Magic number (0x42540601 for big-endian checksums)
//	  4       4     File format version (1000000)
//	  8       4     Database page size
//	  12      4     Checkpoint sequence number
//	  16      4     Salt-1 (random value, changes with each WAL reset)
//	  20      4     Salt-2 (random value)
//	  24      4     Checksum-1 (of first 24 bytes)
//	  28      4     Checksum-2
//
//	Frame Header (24 bytes):
//	  Offset  Size  Description
//	  0       4     Page number
//	  4       4     For commit frames: size of database in pages after commit
//	  8       4     Salt-1 (must match WAL header)
//	  12      4     Salt-2 (must match WAL header)
//	  16      4     Checksum-1 (cumulative of frame header + page data)
//	  20      4     Checksum-2
//
// A frame is a "commit frame" if the database-size field (offset 4) is non-zero.
// The WAL is read during recovery and by readers to find the latest version of pages.
//
// Shared memory (.shm file):
//
// The WAL index is stored in a memory-mapped .shm file, enabling multiple
// processes to coordinate access to the WAL. On linux/amd64, this uses mmap
// with POSIX fcntl locks. On other platforms, a heap-based fallback is used
// (single-process only).
//
// The shm contains:
//   - WAL index header (region 0): metadata about WAL state
//   - Hash tables: mapping page numbers to WAL frame positions
//   - Lock slots: coordinating readers, writer, and checkpoint
//
import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/bits"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// DiagReuseFrames and DiagAppendFrames are diagnostic counters incremented
// from writeFrames. Used by benchmarks to verify the in-tx frame-reuse path
// fires under a given workload. Cheap atomic adds; lifetime totals.
//
// DiagDisableReuse, when true, skips the in-tx frame-reuse branch in
// writeFrames so benchmarks can A/B-compare against the no-reuse baseline
// without checking out a separate revision.
var (
	DiagReuseFrames  atomic.Uint64
	DiagAppendFrames atomic.Uint64
	DiagDisableReuse atomic.Bool
)

const (
	walHeaderSize = 32
	walFrameSize  = 24 // frame header only, page data follows

	walMagic   = 0x42540601 // "BT" prefix + version, distinct from SQLite's 0x377f0682
	walVersion = 1000000    // our own version, distinct from SQLite's 3007000

	// WAL index (shared memory) constants
	walIndexHeaderSize = 48
	walHashSize        = 4096 // entries per hash table segment

	// SHM hash table layout constants (matching SQLite's wal-index hash tables).
	// Each shm region (32KB) stores a hash table segment mapping page numbers
	// to WAL frame positions. Region 0 also contains the WAL index header.
	htNPage = 4096 // max frame entries per hash segment (power of 2)
	htNSlot = 8192 // hash slots per segment (2 * htNPage, power of 2)
	htHash1 = 383  // hash multiplier (prime)

	htHdrSize = 136 // header area in region 0 (two copies of WalIndexHdr + WalCkptInfo)

	// Checkpoint info offsets in region 0
	htCkptOff     = 96  // nBackfill (4 bytes)
	htReadMarkOff = 100 // aReadMark[0..4] (5 * 4 = 20 bytes)

	// nBackfillAttempted offset in region 0 (after aReadMark + aLock).
	// Layout: nBackfill(4) + aReadMark(20) + aLock(8) = 32 bytes from offset 96.
	// nBackfillAttempted is at offset 128, matching SQLite's WalCkptInfo layout.
	htNBackfillAttemptedOff = 128

	// Hash table data offsets
	htPgnoOff0     = htHdrSize   // aPgno start in region 0 (byte 136)
	htHashArrayOff = htNPage * 4 // aHash start in all regions (byte 16384)

	// Number of frame entries in region 0 (reduced by header)
	htNPageOne = htNPage - (htHdrSize / 4) // 4062
)

// CheckpointMode specifies the type of checkpoint to perform.
// Modeled after SQLite's SQLITE_CHECKPOINT_* constants.
type CheckpointMode int

const (
	// CheckpointPassive checkpoints as many frames as possible without waiting
	// for any database readers or writers to finish. The busy handler is never
	// invoked. Might leave the checkpoint unfinished if there are concurrent
	// readers or writers.
	CheckpointPassive CheckpointMode = iota

	// CheckpointFull blocks (invokes the busy handler) until there is no
	// database writer and all readers are reading from the most recent
	// database snapshot. It then checkpoints all frames in the log file and
	// syncs the database file. Blocks new writers while pending, but new
	// readers are allowed to continue. Does not reset the WAL.
	//
	// Returns ErrBusy if active readers/writers prevented copying the entire
	// WAL into the database, or if the requested mode had to be downgraded to
	// PASSIVE because the writer lock was busy. This mirrors SQLite's
	// SQLITE_BUSY contract for non-PASSIVE checkpoints (wal.c:2352-2356,
	// wal.c:4425): BUSY means "retry" — the data path is unchanged and the
	// frames that could be copied were copied.
	CheckpointFull

	// CheckpointRestart works the same as CheckpointFull with the addition
	// that after checkpointing it blocks (calls the busy handler) until all
	// readers are reading from the database file only. This ensures that the
	// next writer will restart the log file from the beginning. Blocks new
	// writers while pending, but does not impede readers.
	//
	// Returns ErrBusy (and does NOT reset the WAL) if the backfill was
	// incomplete because active readers/writers blocked it, or if the mode was
	// downgraded to PASSIVE because the writer lock was busy — so the caller
	// can tell the WAL was not actually reset and can retry. Mirrors SQLite
	// (wal.c:2352-2356 short-circuits before the eMode>=RESTART reset branch;
	// wal.c:4425 re-surfaces BUSY on a write-lock downgrade).
	CheckpointRestart

	// CheckpointTruncate works the same as CheckpointRestart with the addition
	// that it also truncates the log file to zero bytes.
	//
	// Returns ErrBusy (and does NOT truncate/reset the WAL) under the same
	// incomplete-backfill or write-lock-downgrade conditions as
	// CheckpointRestart, so the caller can tell the WAL was not truncated and
	// can retry. Mirrors SQLite (wal.c:2352-2356, wal.c:4425).
	CheckpointTruncate
)

// BusyHandler is a callback invoked when a lock cannot be acquired.
// It is called repeatedly with an incrementing count (starting at 0)
// until it returns false (give up) or the lock is acquired.
// Modeled after SQLite's sqlite3_busy_handler() callback.
type BusyHandler func(count int) bool

// DefaultBusyTimeout returns a BusyHandler that retries with exponential
// backoff up to the given total timeout duration. Modeled after SQLite's
// sqliteDefaultBusyCallback (main.c): the handler is stateless, computing
// the cumulative sleep from the count parameter alone. This makes it safe
// for concurrent use from multiple walBusyLock call sites.
//
// Delay schedule (ms): 1, 2, 5, 10, 15, 20, 25, 25, 25, 50, 50, 100, ...
// Matches SQLite's delays[] table; after the table is exhausted the last
// delay (100ms) repeats.
func DefaultBusyTimeout(timeout time.Duration) BusyHandler {
	if timeout <= 0 {
		return nil
	}
	tmout := timeout.Milliseconds()
	return func(count int) bool {
		// SQLite's delays[] and totals[] tables (main.c:1717-1720).
		// delays[i] is the sleep for attempt i; totals[i] is the
		// cumulative sleep before attempt i.
		var delays = [...]int64{1, 2, 5, 10, 15, 20, 25, 25, 25, 50, 50, 100}
		var totals = [...]int64{0, 1, 3, 8, 18, 33, 53, 78, 103, 128, 178, 228}
		nDelay := len(delays)

		var delay, prior int64
		if count < nDelay {
			delay = delays[count]
			prior = totals[count]
		} else {
			delay = delays[nDelay-1]
			prior = totals[nDelay-1] + delay*int64(count-(nDelay-1))
		}
		if prior+delay > tmout {
			delay = tmout - prior
			if delay <= 0 {
				return false
			}
		}
		time.Sleep(time.Duration(delay) * time.Millisecond)
		return true
	}
}

// walBusyLock attempts to acquire a lock on the given slot, retrying via
// the busy handler if the lock is busy.
// If xBusy is nil, returns ErrBusy immediately on failure.
// Modeled after SQLite's walBusyLock().
// DRIFT: busy-handler retry count resets per walBusyLock call vs C per-connection nBusy See docs/btree/NOTES.md#drift-108-busy-handler-retry-count-resets-per-call
// DRIFT: walBusyLock locks single slot; C locks n consecutive slots atomically See docs/btree/NOTES.md#drift-109-walbusylock-locks-single-slot-not-n-consecutive
func walBusyLock(wi *walIndex, xBusy BusyHandler, slot int, lockType int) error {
	var count int
	for {
		err := wi.lock(slot, lockType)
		if err == nil {
			return nil
		}
		if err != ErrBusy {
			return err
		}
		if xBusy == nil || !xBusy(count) {
			return ErrBusy
		}
		count++
	}
}

// walHeader represents the WAL file header.
type walHeader struct {
	magic      uint32
	version    uint32
	pageSize   uint32
	checkpoint uint32
	salt1      uint32
	salt2      uint32
	checksum1  uint32
	checksum2  uint32
}

func (wh *walHeader) serialize(buf []byte) {
	binary.BigEndian.PutUint32(buf[0:4], wh.magic)
	binary.BigEndian.PutUint32(buf[4:8], wh.version)
	binary.BigEndian.PutUint32(buf[8:12], wh.pageSize)
	binary.BigEndian.PutUint32(buf[12:16], wh.checkpoint)
	binary.BigEndian.PutUint32(buf[16:20], wh.salt1)
	binary.BigEndian.PutUint32(buf[20:24], wh.salt2)
	c1, c2 := walChecksum(buf[0:24], 0, 0)
	binary.BigEndian.PutUint32(buf[24:28], c1)
	binary.BigEndian.PutUint32(buf[28:32], c2)
}

func (wh *walHeader) deserialize(buf []byte) error {
	if len(buf) < walHeaderSize {
		return ErrWALCorrupt
	}
	wh.magic = binary.BigEndian.Uint32(buf[0:4])
	if wh.magic != walMagic {
		return ErrWALCorrupt
	}
	wh.version = binary.BigEndian.Uint32(buf[4:8])
	wh.pageSize = binary.BigEndian.Uint32(buf[8:12])
	wh.checkpoint = binary.BigEndian.Uint32(buf[12:16])
	wh.salt1 = binary.BigEndian.Uint32(buf[16:20])
	wh.salt2 = binary.BigEndian.Uint32(buf[20:24])
	wh.checksum1 = binary.BigEndian.Uint32(buf[24:28])
	wh.checksum2 = binary.BigEndian.Uint32(buf[28:32])

	// Verify header checksum
	c1, c2 := walChecksum(buf[0:24], 0, 0)
	if c1 != wh.checksum1 || c2 != wh.checksum2 {
		return ErrWALCorrupt
	}

	// Validate version — matches SQLite walIndexRecover (wal.c:1441-1446):
	// version != WAL_MAX_VERSION returns SQLITE_CANTOPEN, never a
	// destructive recovery. The header checksum already validated above,
	// so this is a genuine version difference, not corruption —
	// ErrWALVersion makes recoverLocked refuse to open instead of
	// truncating a WAL full of committed transactions written by a newer
	// binary.
	if wh.version != walVersion {
		return fmt.Errorf("%w: wal version %d, this binary supports %d", ErrWALVersion, wh.version, walVersion)
	}

	// Validate page size — matches SQLite walIndexRecover (wal.c:1414-1419).
	// Must be a power of two within [MinPageSize, MaxPageSize]. A corrupted
	// value would mislead recovery's frame-size arithmetic and could cause
	// out-of-bounds allocation.
	if wh.pageSize < MinPageSize || wh.pageSize > MaxPageSize || wh.pageSize&(wh.pageSize-1) != 0 {
		return ErrWALCorrupt
	}

	return nil
}

// walFrame represents a single WAL frame header.
type walFrame struct {
	pgno      uint32
	dbSize    uint32 // non-zero for commit frames
	salt1     uint32
	salt2     uint32
	checksum1 uint32
	checksum2 uint32
}

func (wf *walFrame) serialize(buf []byte) {
	binary.BigEndian.PutUint32(buf[0:4], wf.pgno)
	binary.BigEndian.PutUint32(buf[4:8], wf.dbSize)
	binary.BigEndian.PutUint32(buf[8:12], wf.salt1)
	binary.BigEndian.PutUint32(buf[12:16], wf.salt2)
	binary.BigEndian.PutUint32(buf[16:20], wf.checksum1)
	binary.BigEndian.PutUint32(buf[20:24], wf.checksum2)
}

func (wf *walFrame) deserialize(buf []byte) {
	wf.pgno = binary.BigEndian.Uint32(buf[0:4])
	wf.dbSize = binary.BigEndian.Uint32(buf[4:8])
	wf.salt1 = binary.BigEndian.Uint32(buf[8:12])
	wf.salt2 = binary.BigEndian.Uint32(buf[12:16])
	wf.checksum1 = binary.BigEndian.Uint32(buf[16:20])
	wf.checksum2 = binary.BigEndian.Uint32(buf[20:24])
}

// walChecksum computes the WAL checksum over 32-bit big-endian words.
// Matches SQLite's walChecksumBytes() paired-word recurrence:
//
//	s1 += x[i]   + s2;
//	s2 += x[i+1] + s1;
//
// Data is interpreted as big-endian 32-bit words (since our walMagic has the
// big-endian checksum bit set), processed in pairs. The input length must be
// a multiple of 8 bytes.
//
// Uses unsafe pointer arithmetic to eliminate bounds checking in the hot loop.
func walChecksum(data []byte, s1, s2 uint32) (uint32, uint32) {
	if len(data) < 8 {
		return s1, s2
	}
	n := len(data) / 4
	p := unsafe.Pointer(&data[0])
	i := 0
	// Unrolled 8x (4 pairs) for throughput
	for ; i+7 < n; i += 8 {
		base := unsafe.Add(p, uintptr(i)*4)
		w0 := bits.ReverseBytes32(*(*uint32)(base))
		w1 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 4)))
		s1 += w0 + s2
		s2 += w1 + s1

		w2 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 8)))
		w3 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 12)))
		s1 += w2 + s2
		s2 += w3 + s1

		w4 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 16)))
		w5 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 20)))
		s1 += w4 + s2
		s2 += w5 + s1

		w6 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 24)))
		w7 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(base, 28)))
		s1 += w6 + s2
		s2 += w7 + s1
	}
	// Handle remaining pairs (n is always even since len is multiple of 8)
	for ; i+1 < n; i += 2 {
		w0 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(p, uintptr(i)*4)))
		w1 := bits.ReverseBytes32(*(*uint32)(unsafe.Add(p, uintptr(i+1)*4)))
		s1 += w0 + s2
		s2 += w1 + s1
	}
	return s1, s2
}

// readMarkNotUsed is the sentinel value for an unused read mark slot.
const readMarkNotUsed = uint32(0xFFFFFFFF)

// errWALRetry is an internal sentinel signaling that the caller should retry.
// Used by (a) tryBeginRead when SHM state changed between metadata read and
// lock acquisition (beginRead's 5000-attempt loop consumes it), and (b) the
// ensureHeaderInitialized helper when a peer holds a blocking lock and the
// operation must be re-attempted. Callers outside beginRead must implement
// their own retry loop or propagate as BUSY-equivalent.
var errWALRetry = errors.New("btree: WAL retry")

// walIndexHdrSize is the size of one WalIndexHdr in the SHM (48 bytes),
// matching SQLite's struct WalIndexHdr.
const walIndexHdrSize = 48

// WalIndexHdr mirrors SQLite's WalIndexHdr struct (48 bytes).
// Two copies are stored at the start of SHM region 0, followed by WalCkptInfo.
// The dual-copy design allows readers to detect torn writes by comparing both copies.
//
// Layout (matching SQLite):
//
//	Offset  Size  Field
//	0       4     iVersion      -- wal-index format version
//	4       4     unused        -- padding
//	8       4     iChange       -- counter incremented each transaction
//	12      1     isInit        -- 1 when initialized
//	13      1     bigEndCksum   -- 1 if WAL checksums are big-endian
//	14      2     szPage        -- database page size (1 means 65536)
//	16      4     mxFrame       -- index of last valid frame in WAL
//	20      4     nPage         -- size of database in pages
//	24      8     aFrameCksum   -- checksum of last frame in log
//	32      8     aSalt         -- salt values from WAL header
//	40      8     aCksum        -- checksum over all prior fields (bytes 0..39)
type WalIndexHdr struct {
	iVersion    uint32
	unused      uint32
	iChange     uint32
	isInit      uint8
	bigEndCksum uint8
	szPage      uint16
	mxFrame     uint32
	nPage       uint32
	aFrameCksum [2]uint32
	aSalt       [2]uint32
	aCksum      [2]uint32
}

// serialize writes the WalIndexHdr into a 48-byte buffer (little-endian,
// matching SQLite's native byte order for the wal-index on little-endian platforms).
func (h *WalIndexHdr) serialize(buf []byte) {
	binary.LittleEndian.PutUint32(buf[0:4], h.iVersion)
	binary.LittleEndian.PutUint32(buf[4:8], h.unused)
	binary.LittleEndian.PutUint32(buf[8:12], h.iChange)
	buf[12] = h.isInit
	buf[13] = h.bigEndCksum
	binary.LittleEndian.PutUint16(buf[14:16], h.szPage)
	binary.LittleEndian.PutUint32(buf[16:20], h.mxFrame)
	binary.LittleEndian.PutUint32(buf[20:24], h.nPage)
	binary.LittleEndian.PutUint32(buf[24:28], h.aFrameCksum[0])
	binary.LittleEndian.PutUint32(buf[28:32], h.aFrameCksum[1])
	binary.LittleEndian.PutUint32(buf[32:36], h.aSalt[0])
	binary.LittleEndian.PutUint32(buf[36:40], h.aSalt[1])
	binary.LittleEndian.PutUint32(buf[40:44], h.aCksum[0])
	binary.LittleEndian.PutUint32(buf[44:48], h.aCksum[1])
}

// deserialize reads a WalIndexHdr from a 48-byte buffer.
func (h *WalIndexHdr) deserialize(buf []byte) {
	h.iVersion = binary.LittleEndian.Uint32(buf[0:4])
	h.unused = binary.LittleEndian.Uint32(buf[4:8])
	h.iChange = binary.LittleEndian.Uint32(buf[8:12])
	h.isInit = buf[12]
	h.bigEndCksum = buf[13]
	h.szPage = binary.LittleEndian.Uint16(buf[14:16])
	h.mxFrame = binary.LittleEndian.Uint32(buf[16:20])
	h.nPage = binary.LittleEndian.Uint32(buf[20:24])
	h.aFrameCksum[0] = binary.LittleEndian.Uint32(buf[24:28])
	h.aFrameCksum[1] = binary.LittleEndian.Uint32(buf[28:32])
	h.aSalt[0] = binary.LittleEndian.Uint32(buf[32:36])
	h.aSalt[1] = binary.LittleEndian.Uint32(buf[36:40])
	h.aCksum[0] = binary.LittleEndian.Uint32(buf[40:44])
	h.aCksum[1] = binary.LittleEndian.Uint32(buf[44:48])
}

// computeCksum computes the aCksum field over bytes 0..39 of the header.
// Uses the WAL checksum with native byte order (nativeCksum=true in SQLite,
// which on little-endian means we interpret as native u32 words).
func (h *WalIndexHdr) computeCksum() {
	var buf [40]byte
	binary.LittleEndian.PutUint32(buf[0:4], h.iVersion)
	binary.LittleEndian.PutUint32(buf[4:8], h.unused)
	binary.LittleEndian.PutUint32(buf[8:12], h.iChange)
	buf[12] = h.isInit
	buf[13] = h.bigEndCksum
	binary.LittleEndian.PutUint16(buf[14:16], h.szPage)
	binary.LittleEndian.PutUint32(buf[16:20], h.mxFrame)
	binary.LittleEndian.PutUint32(buf[20:24], h.nPage)
	binary.LittleEndian.PutUint32(buf[24:28], h.aFrameCksum[0])
	binary.LittleEndian.PutUint32(buf[28:32], h.aFrameCksum[1])
	binary.LittleEndian.PutUint32(buf[32:36], h.aSalt[0])
	binary.LittleEndian.PutUint32(buf[36:40], h.aSalt[1])
	// Use walChecksumNative for native-endian word processing (like SQLite does
	// for the wal-index header checksum).
	h.aCksum[0], h.aCksum[1] = walChecksumNative(buf[:], 0, 0)
}

// walChecksumNative computes the WAL checksum treating data as native-endian
// 32-bit words (no byte swap). Used for wal-index header checksums.
// Same paired-word recurrence as walChecksum but without byte swapping.
func walChecksumNative(data []byte, s1, s2 uint32) (uint32, uint32) {
	if len(data) < 8 {
		return s1, s2
	}
	n := len(data) / 4
	p := unsafe.Pointer(&data[0])
	i := 0
	for ; i+1 < n; i += 2 {
		w0 := *(*uint32)(unsafe.Add(p, uintptr(i)*4))
		w1 := *(*uint32)(unsafe.Add(p, uintptr(i+1)*4))
		s1 += w0 + s2
		s2 += w1 + s1
	}
	return s1, s2
}

// walIndex manages the WAL index stored in shared memory.
// It maps page numbers to their latest WAL frame positions.
// The index is backed by the shm interface, which may be mmap'd
// for multi-process access or heap-backed for single-process.
type walIndex struct {
	// mu protects pageMap only. All scalar fields (maxFrame, maxPage,
	// nBackfill, nBackfillAttempted, aReadMark) are atomic.Uint32 and
	// must be accessed via Load/Store without holding mu. This matches
	// SQLite's lock-free walTryBeginRead design. Do NOT add mu.RLock/Lock
	// around atomic field accesses.
	//
	// SQLite has no process-local copies of mxCommitFrame, nBackfill, or
	// aReadMark — those values live ONLY in the mmap'd SHM region (via volatile
	// WalCkptInfo* pointer). We maintain process-local atomic.Uint32 copies
	// alongside SHM because:
	//   - In-process mode (heapShm) has no mmap'd region — process-local atomics
	//     ARE the single source of truth.
	//   - walIndex.get() reads nBackfill.Load()+1 as minFrame — this code path is
	//     shared by in-process and multi-process modes.
	//   - Multi-process tryBeginReadMultiProcess reads from SHM (shmNBackfill,
	//     shmReadMark) then syncs nBackfill to process-local at the end for get().
	mu       sync.RWMutex
	shm      shm                 // platform-specific shared memory
	pageMap  map[uint32][]uint32 // pgno -> sorted list of frame indices (1-based)
	maxFrame atomic.Uint32       // highest valid frame (committed + spilled)
	// mxCommitFrame is the process-local commit-frame cursor. Do NOT read
	// via bare .Load — the compiler blocks that. For local reads use
	// mxCommitFrame.LoadLocal(); for cross-process authoritative reads
	// use (*wal).authoritativeMxFrame(). See mxframe.go for rationale.
	mxCommitFrame commitFrameCounter
	maxPage       atomic.Uint32 // database size at last commit
	nBackfill     atomic.Uint32 // frames already checkpointed

	// restarts counts the WAL restarts of this process's index (reset),
	// twice each: odd while one is zeroing the frame numbers (a seqlock).
	// The synthesized header of the in-process and in-memory modes carries
	// it (synthHdr), so a snapshot taken before a restart and a commit
	// after it that ends on the same frame number are not the same key to
	// what is remembered per snapshot (snapCountersMemo, the reader cache).
	restarts atomic.Uint32

	// nBackfillAttempted is the highest frame that a checkpoint has attempted
	// to copy back to the database. It is set BEFORE backfilling begins, so
	// that after a crash during checkpoint, recovery knows which frames may
	// have been partially written. nBackfillAttempted >= nBackfill always.
	// Matches SQLite's WalCkptInfo.nBackfillAttempted (issue 7.7).
	nBackfillAttempted atomic.Uint32

	// hdr is the current WalIndexHdr, matching SQLite's pWal->hdr.
	// Contains all 11 fields from the SQLite WalIndexHdr struct.
	hdr WalIndexHdr

	// iChange is incremented on each write transaction.
	iChange uint32

	// inProcess indicates heap-backed shm (no multi-process coordination needed).
	inProcess bool

	// aReadMark tracks each reader's WAL snapshot position.
	// Slot 0 is special: readers on slot 0 read entirely from the DB (nBackfill == maxFrame).
	// Slots 1-4 are for readers that need WAL frames.
	aReadMark [5]atomic.Uint32
}

func newWalIndex(shmPath string, inProcess bool) (*walIndex, error) {
	var s shm
	if inProcess {
		s = newHeapShm()
	} else {
		var err error
		s, err = newPlatformShm(shmPath)
		if err != nil {
			return nil, err
		}
	}
	wi := &walIndex{
		shm:       s,
		pageMap:   make(map[uint32][]uint32),
		inProcess: inProcess,
	}
	// Initialize all read marks as unused
	for i := range wi.aReadMark {
		wi.aReadMark[i].Store(readMarkNotUsed)
	}
	return wi, nil
}

// set records a page at a given frame position.
// In-process mode writes the process-local pageMap (which is the sole source
// of truth when there is no multi-process SHM to consult). Multi-process mode
// relies on the SHM hash written below — matching SQLite's walFrames →
// walIndexAppend (wal.c:2900, 1295-1338) where SHM hash is the authoritative
// page→frame index.
func (wi *walIndex) set(pgno, frame uint32) error {
	if wi.inProcess {
		wi.mu.Lock()
		frames := wi.pageMap[pgno]
		if frames == nil {
			frames = make([]uint32, 0, 4)
		}
		wi.pageMap[pgno] = append(frames, frame)
		wi.mu.Unlock()
	}
	if frame > wi.maxFrame.Load() {
		wi.maxFrame.Store(frame)
	}
	// Propagate an ErrCorrupt (full/over-probed hash segment) so a single-frame
	// write aborts like C's walFrames loop (wal.c:4229) instead of silently
	// dropping the mapping.
	return wi.shmHashWrite(pgno, frame)
}

// setBatch records multiple page->frame mappings under a single lock and
// publishes them to the SHM hash tables.
// DRIFT: wal-index updated by one post-loop setBatch (eager shmHashWrite); C replays PGHDR_WAL_APPEND See docs/btree/NOTES.md#old-drift-batched-walindex-setbatch
func (wi *walIndex) setBatch(pages []*page, startFrame uint32, commit bool) error {
	_ = commit
	if wi.inProcess {
		wi.mu.Lock()
		for i, p := range pages {
			frame := startFrame + uint32(i)
			frames := wi.pageMap[p.pgno]
			if frames == nil {
				frames = make([]uint32, 0, 4)
			}
			wi.pageMap[p.pgno] = append(frames, frame)
		}
		wi.mu.Unlock()
	}
	if f := startFrame + uint32(len(pages)) - 1; f > wi.maxFrame.Load() {
		wi.maxFrame.Store(f)
	}
	// Propagate the first ErrCorrupt (full/over-probed hash segment) so the
	// commit aborts like C's walFrames loop (wal.c:4229 stops the loop, skips
	// walIndexWriteHdr, returns rc) instead of silently dropping the mapping.
	for i, p := range pages {
		if err := wi.shmHashWrite(p.pgno, startFrame+uint32(i)); err != nil {
			return err
		}
	}
	return nil
}

// rollbackToFrame removes all pageMap entries with frame > target and restores
// maxFrame to target. Also cleans up SHM hash entries for the rolled-back
// frames — matches SQLite's walCleanupHash (wal.c:1247-1282) invoked on
// savepoint rollback from sqlite3WalSavepointUndo.
// Called under w.index exclusive write lock.
// DRIFT: shmCleanupFromFrame zeros all segments above target; C zeros only mxFrame's segment See docs/btree/NOTES.md#drift-95-shmcleanupfromframe-zeros-all-segments-above-target
func (wi *walIndex) rollbackToFrame(target uint32) {
	oldMax := wi.maxFrame.Load()
	if wi.inProcess {
		wi.mu.Lock()
		for pgno, frames := range wi.pageMap {
			// Find cutoff: keep only frames <= target
			n := len(frames)
			for n > 0 && frames[n-1] > target {
				n--
			}
			if n == 0 {
				delete(wi.pageMap, pgno)
			} else if n < len(frames) {
				wi.pageMap[pgno] = frames[:n]
			}
		}
		wi.mu.Unlock()
	}
	wi.maxFrame.Store(target)
	if oldMax > target {
		wi.shmCleanupFromFrame(target, oldMax)
	}
}

// resetIReCksumIfPast clears w.iReCksum if it refers to a frame that
// has been rolled back past newMxFrame. Mirrors SQLite wal.c:3832-3834
// in sqlite3WalSavepointUndo.
func (w *wal) resetIReCksumIfPast(newMxFrame uint32) {
	if w.iReCksum > newMxFrame {
		w.iReCksum = 0
	}
}

// shmCleanupFromFrame zeros out SHM hash entries for frames in (target, maxFrame].
// Caller must hold lockWrite exclusively so no peer can read or write SHM hash
// concurrently — this matches SQLite's walCleanupHash invariant (wal.c:1236,
// "assert( pWal->writeLock )").
//
// For the segment containing target+1: SQLite's selective approach —
// `if aHash[i] > iLimit then aHash[i] = 0`, then `memset(&aPgno[iLimit], 0, …)`
// (wal.c:1258-1271). This preserves linear-probe chains for the idx <= iLimit
// entries that remain valid.
//
// For strictly-later segments: zero the full region body (aPgno + aHash).
// SQLite does not need this step because `walIndexAppend` zero-inits a new
// segment on its first write (wal.c:1315-1319). quarrydb's setBatch does not
// have that zero-init step, so trailing segments would retain dangling entries
// from the rolled-back writes without this cleanup.
func (wi *walIndex) shmCleanupFromFrame(target, maxFrame uint32) {
	if maxFrame <= target {
		return
	}
	startSeg, _ := htFrameSegIdx(target + 1)
	endSeg, _ := htFrameSegIdx(maxFrame)
	for seg := startSeg; seg <= endSeg; seg++ {
		region, err := wi.shm.region(seg, false)
		if err != nil {
			continue
		}
		pgnoBase, nEntry, iZero := htSegmentInfo(seg)
		if target <= iZero {
			// Trailing segment: every frame indexed here is > target. Zero both
			// aPgno and aHash wholesale. The preceding `target == iZero` case
			// means this segment's aPgno[0] == frame (iZero+1) > target.
			for i := 0; i < nEntry; i++ {
				binary.LittleEndian.PutUint32(region[pgnoBase+i*4:], 0)
			}
			clear(region[htHashArrayOff : htHashArrayOff+htNSlot*2])
			continue
		}
		// SQLite's walCleanupHash: selectively zero slots whose indexed frame
		// is beyond iLimit, then memset the tail of aPgno.
		iLimit := uint16(target - iZero) // target's idx within this segment, 1-based
		for h := 0; h < htNSlot; h++ {
			slotOff := htHashArrayOff + h*2
			v := binary.LittleEndian.Uint16(region[slotOff:])
			if v > iLimit {
				binary.LittleEndian.PutUint16(region[slotOff:], 0)
			}
		}
		for i := int(iLimit); i < nEntry; i++ {
			binary.LittleEndian.PutUint32(region[pgnoBase+i*4:], 0)
		}
	}
}

// getInTxRange returns the frame for pgno within [minFrame, maxFrame],
// or 0 if none exists. Used by the frame-reuse path in writeFrames to
// locate an existing frame from the current transaction's range. Direct
// analog of SQLite's walFindFrame with a caller-supplied minFrame
// (wal.c:3554 uses pWal->minFrame; we let the caller pass iFirst).
//
// In-process mode walks pageMap; multi-process mode consults the SHM
// hash via shmHashGet.
func (wi *walIndex) getInTxRange(pgno, maxFrame, minFrame uint32) (uint32, error) {
	if wi.inProcess {
		wi.mu.RLock()
		frames := wi.pageMap[pgno]
		wi.mu.RUnlock()
		for i := len(frames) - 1; i >= 0; i-- {
			if frames[i] <= maxFrame && frames[i] >= minFrame {
				return frames[i], nil
			}
		}
		return 0, nil
	}
	return wi.shmHashGet(pgno, maxFrame, minFrame)
}

// liveMinFrame returns the CURRENT checkpoint frontier bound (nBackfill+1)
// for WAL lookups. Valid only for callers that cannot race a WAL restart:
// the writer (restart needs the write lock) and open/recovery paths. Reader
// transactions must NOT use this — they capture minFrame once at beginRead
// (like SQLite's pWal->minFrame, wal.c:3239) so a peer's restart cannot
// make recycled frame numbers of the NEW WAL generation pass their old
// snapshot's maxFrame bound.
func (wi *walIndex) liveMinFrame() uint32 {
	if wi.inProcess {
		return wi.nBackfill.Load() + 1
	}
	return wi.shmNBackfill() + 1
}

// testInProcessReadSnapshotHook, when non-nil, runs in the in-process read
// begin between its lock-free reads of the restart count and of the frame
// numbers; testInProcessFramesReadHook after the frame numbers, before any
// lock; testInProcessReuseSlotHook between the scan of the marks and the
// shared lock on the slot it chose; testInProcessFreshSlotHook once a fresh
// slot is held shared, before its re-validation; testResetMidHook inside a
// WAL restart, the frame numbers zeroed and the count still odd. Test-only.
var (
	testInProcessReadSnapshotHook func()
	testInProcessFramesReadHook   func()
	testInProcessReuseSlotHook    func()
	testInProcessFreshSlotHook    func()
	testResetMidHook              func()
)

// synthHdr is the header of a snapshot in the in-process and in-memory
// modes, which keep no WAL-index header: the frame ceiling and the restart
// count (iChange, unused otherwise), no salts (WalIndexHdr.synthesized).
func (wi *walIndex) synthHdr(mxFrame uint32) WalIndexHdr {
	return WalIndexHdr{isInit: 1, mxFrame: mxFrame, iChange: wi.restarts.Load()}
}

// get returns the frame containing the latest version of pgno within
// [minFrame, maxFrame], or 0 if not in WAL. maxFrame is the snapshot's
// visibility ceiling; minFrame is the snapshot's checkpoint-frontier floor
// (frames below it were already backfilled to the DB file). Both come from
// the caller's snapshot — readers thread the beginRead-captured value,
// writers pass liveMinFrame(). Matches SQLite walFindFrame (wal.c:3554-3582)
// with pWal->minFrame supplied by walTryBeginRead.
// DRIFT: WAL hash-probe full-chain (nCollide) CORRUPT signal dropped in get/shmHashGet See docs/btree/NOTES.md#drift-93-wal-hash-probe-full-chain-corruption-signal-dropped
// DRIFT: in-process WAL lookup via Go map (O(1)) vs SQLite hash scan; cross-process still uses SHM See docs/btree/NOTES.md#old-drift-pagemap-same-process-lookup
func (wi *walIndex) get(pgno, maxFrame, minFrame uint32) (uint32, error) {
	if wi.inProcess {
		// In-process: no SHM to consult; pageMap is the sole source of truth.
		wi.mu.RLock()
		frames := wi.pageMap[pgno]
		wi.mu.RUnlock()
		for i := len(frames) - 1; i >= 0; i-- {
			if frames[i] <= maxFrame && frames[i] >= minFrame {
				return frames[i], nil
			}
		}
		return 0, nil
	}
	// Multi-process: SHM hash tables are the sole source of truth, matching
	// SQLite's walFindFrame (wal.c:3554-3582).
	return wi.shmHashGet(pgno, maxFrame, minFrame)
}

// getLatest returns the latest WAL frame for pgno, or 0 if the page is not
// in the WAL. Used to detect whether a cached page may have been updated
// beyond a reader's snapshot. The caller compares the result against its
// walMaxFrame (which is bounded by mxCommitFrame from beginRead) to decide
// whether the cached page is still valid.
//
// In multi-process mode this consults SHM hash exclusively (the SQLite-
