package btree

// Pager manages page I/O, the page cache, and coordinates with the WAL.
// Modeled after SQLite's pager.c.
//
// The pager is the layer between the B-tree and the file system. It provides:
//   - Reading pages from the database file or WAL
//   - Writing dirty pages through the WAL
//   - Page cache management
//   - Transaction commit/rollback coordination

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// pagerState represents the pager's state machine.
type pagerState int32

const (
	pagerOpen   pagerState = iota // File opened, no transaction
	pagerReader                   // Read transaction active
	pagerWriter                   // Write transaction active
	pagerError                    // Error state, requires rollback
)

// spillFlag constants control when the pagerStress callback is inhibited.
// Modeled after SQLite's SPILLFLAG_* constants (pager.c:447-449).
const (
	spillFlagOff      uint8 = 0x01 // Never spill cache (user request)
	spillFlagRollback uint8 = 0x02 // Currently rolling back, suppress spill
)

// masterStore is the authoritative page store for InMemory databases.
// It replaces the database file as the "disk" backing, holding checkpointed
// page data that has been flushed from the WAL. Protected by a RWMutex so
// readers can access checkpointed pages concurrently with checkpoint writes.
type masterStore struct {
	mu    sync.RWMutex
	pages map[uint32][]byte // pgno -> page data copy
}

// readPageInto copies the page data for pgno into dst. Returns true if found.
func (ms *masterStore) readPageInto(pgno uint32, dst []byte) bool {
	ms.mu.RLock()
	src, ok := ms.pages[pgno]
	if ok {
		copy(dst, src)
	}
	ms.mu.RUnlock()
	return ok
}

// writePage stores a copy of src as the page data for pgno.
func (ms *masterStore) writePage(pgno uint32, src []byte) {
	ms.mu.Lock()
	if existing, ok := ms.pages[pgno]; ok {
		copy(existing, src)
	} else {
		data := make([]byte, len(src))
		copy(data, src)
		ms.pages[pgno] = data
	}
	ms.mu.Unlock()
}

// pager manages database pages, cache, and WAL interaction.
type pager struct {
	mu          sync.RWMutex
	file        fileHandle
	wal         *wal
	writerCache *pcache

	// writerOpMu serializes pager write operations (commit, rollback) so
	// that DB.Close can safely force-rollback an abandoned transaction
	// without racing with a concurrent commit. Per-connection pcache has
	// no mutex, so this pager-level lock is the serialization point.
	writerOpMu  sync.Mutex
	master      *masterStore // InMemory "disk" — holds checkpointed page data
	header      dbHeader
	pageSize    uint32
	path        string
	usableSize_ int           // pageSize - ReservedSpace; immutable after open, safe for concurrent reads
	dbSize      atomic.Uint32 // database size in pages (atomic: writer increments, readers bounds-check)
	state       atomic.Int32  // pagerState

	// balanceQuickDispatchCount counts dispatches into splitLeafRightmostAppend.
	// Test-only: production code never reads it (atomic load is ~ns). Used to
	// verify the dispatch guard exercises both branches in the test matrix.
	balanceQuickDispatchCount atomic.Int64

	// balanceNonrootDispatchCount counts dispatches into balanceNonroot (the
	// general 3-sibling redistribution path, ported from SQLite balance_nonroot
	// at btree.c:8248-9030). Test-only, mirrors balanceQuickDispatchCount: lets
	// the fill-factor test prove the new path actually fired and was not
	// silently swallowed by balance_quick.
	balanceNonrootDispatchCount atomic.Int64

	// lastBalanceNOld / lastBalanceNNew record the nOld / nNew of the most
	// recent balanceNonroot call. Test-only (TestBalanceNonroot_SiblingGather):
	// they pin the NB=3 sibling gather and the k ∈ {nOld-1, nOld, nOld+1}
	// invariant. Production code never reads them.
	lastBalanceNOld atomic.Int64
	lastBalanceNNew atomic.Int64

	// deleteRebalanceDispatchCount counts dispatches into the delete-side merge
	// driver (deleteRebalanceLeaf / deleteRebalanceInterior): the underfull page
	// is funnelled through the same balanceNonroot port as the insert path but
	// with inject.active==false — SQLite drives delete-merge through balance() →
	// balance_nonroot() the same way (btree.c:10005-10010). Mirrors
	// balanceNonrootDispatchCount; lets the fill-factor test prove the
	// delete-rebalance path actually fired.
	deleteRebalanceDispatchCount atomic.Int64

	// Savepoint support: snapshots of dirty pages at savepoint boundaries
	savepoints []savepointState

	// cursors is the writer's open cursors (BtShared.pCursor, btreeInt.h):
	// the list saveAllCursors walks before a tree changes under them.
	// Writer-goroutine only, like the writer cache they pin; reset as the
	// write transaction ends. A reader's cursors are never on it.
	cursors *Cursor
	// schemaSeq counts the trees created and dropped in the write
	// transaction; createdRoots are the roots created, with the count as
	// they were. A savepoint records the count as it opens: its rollback
	// revives the cursors a later drop tripped and ends the cursors on a
	// later-created root (SQLite trips every cursor on the rollback of a
	// savepoint that changed the schema, vdbe.c OP_Savepoint).
	schemaSeq    uint64
	createdRoots []createdRoot

	// savedHeader is a snapshot of the database header at the start of the
	// write transaction, used to restore p.header on rollback (fix 5.2).
	savedHeader dbHeader

	// WAL snapshot for the current write transaction (set atomically).
	// Readers use per-tx walMaxFrame instead.
	walMaxFrame atomic.Uint32

	// savedWalFrame is the WAL frame count at beginWrite() time.
	// Used to roll back spilled frames on transaction rollback.
	// Atomic because rollbackForClose reads it without the writer lock
	// while beginWrite may be writing it concurrently.
	savedWalFrame atomic.Uint32

	// savedWalCksum1/2 are the WAL cumulative checksums at beginWrite() time.
	// Must be restored on rollback so the next transaction's frames have
	// correct checksums when overwriting spill positions.
	savedWalCksum1 uint32
	savedWalCksum2 uint32

	// doNotSpill is a bitmask of spillFlag* constants that inhibit the
	// pagerStress callback. Modeled after SQLite's Pager.doNotSpill (pager.c:648).
	doNotSpill uint8

	// inProcess uses heap-backed shm (faster, single-process only)
	inProcess bool

	// registryKey is the key this handle holds in openDBs from open until
	// close, "" when it holds none; registryPath is the absolute path the
	// key falls back to; unstableLocked is set while this open holds
	// unstableOpenMu.
	registryKey    string
	registryPath   string
	unstableLocked bool

	// noCommitSync skips fdatasync on WAL commit (deferred durability)
	noCommitSync bool

	// inMemory keeps the entire database in memory with no files on disk
	inMemory bool

	// Reusable slice for collecting dirty pages during commit
	dirtyBuf []*page

	// cellBufScratch holds reusable temp buffers for collectLeafCells /
	// collectInteriorCells, matching SQLite's scratch space (Pager.pTmpSpace /
	// sqlite3ScratchMalloc, pager.c). Each buffer grows to at most the content
	// size of one page, so retained RAM is ~cellScratchMax*pageSize. See
	// scratchPool for the free-list rationale and bounds.
	cellBufScratch scratchPool[byte]

	// cellSliceScratch is the matching free-list of reusable []cellData backing
	// slices (SQLite apCell[]). clearOnPut releases stale cellData headers so
	// they do not pin old cellBuf backing arrays in the GC. Besides the
	// collect* results, balanceNonroot's pooled cell array (b.cells) and
	// rewriteParentAfterBalance's spliced parent cell list draw from this pool.
	cellSliceScratch scratchPool[cellData]

	// Additional balance scratch pools, same bound and single-writer rationale
	// as cellBufScratch. They eliminate the per-balance make() churn that
	// dominated write-path allocation profiles (balanceNonroot +
	// rewriteParentAfterBalance were ~70-80% of allocated bytes):
	//   szScratch   — cellArray.sz (SQLite szCell[])
	//   keyScratch  — rewriteParentAfterBalance's oldDivs/newDivs key splices
	//   pgnoScratch — rewriteParentAfterBalance's oldChildren/newChildren
	szScratch   scratchPool[int]
	keyScratch  scratchPool[[]byte]
	pgnoScratch scratchPool[uint32]

	// backups is the list of in-flight online backups reading from this
	// pager. ~ Pager.pBackup (singly-linked list head in SQLite). Go slice
	// is simpler since we never insert from callback context.
	backups   []*Backup
	backupsMu sync.Mutex

	// hasContent tracks pages that were freed as freelist leaf pages during
	// the current write transaction. When such a page is re-allocated from
	// the freelist, it must NOT use the NOCONTENT optimization because the
	// page's prior content may need to be preserved for savepoint rollback.
	// Matches SQLite's BtShared.pHasContent bitvec (btree.c:617-685).
	//
	// Without this, a page freed and re-allocated within the same transaction
	// after a savepoint would lose its original content: allocateFromFreelist
	// would use getPageNoContent (skipping savepoint journaling). On savepoint
	// rollback the page content is not restored, leading to corrupt overflow
	// chains.
	// This is the exact bug from SQLite ticket 7f7f8026eda387d544b.
	hasContent map[uint32]bool

	// pagePool recycles page objects with their data buffers for uncached
	// (MVCC snapshot) pages, avoiding per-read-transaction heap allocations.
	// Inspired by SQLite's pcache1 free-list recycling (pcache1.c:429-465).
	pagePool sync.Pool

	// openDev / openIno capture the (device, inode) identity of the live DB
	// file at open time. openIdentOK reports whether that identity could be
	// obtained from the OS (false on non-unix / VFS-injected files where no
	// real inode is available). databaseIsUnmoved compares the current
	// on-disk identity against these to detect a file renamed/unlinked/
	// relinked out from under the open fd, mirroring SQLite's
	// SQLITE_FCNTL_HAS_MOVED check (databaseIsUnmoved pager.c:4142-4159 →
	// fileHasMoved os_unix.c:1623-1632). Captured once in pager.open; never
	// mutated afterwards, so no synchronization is needed (close holds p.mu).
	openDev     uint64
	openIno     uint64
	openIdentOK bool

	// useSlab is set once by btree.Open from Options.UsePageSlab.
	// Local bool — no atomic/global reads on hot path.
	useSlab bool

	// closeInvalidated is set by rollbackForClose when DB.Close force-rolls
	// back an in-flight write transaction. Writer-state guards consult it via
	// writeStateErr so the abandoned writer goroutine observes ErrClosed
	// rather than ErrReadOnly. Never cleared: once Close has invalidated the
	// writer, the database is closing for good.
	closeInvalidated atomic.Bool

	// mmapSize caps the DB-file mmap region. 0 disables. Populated
	// from Options.MmapSize at open time; the dbMmap fetcher reads
	// this via newDBMmap. See mmap_db.go.
	mmapSize int64

	// dbMmap is the optional mmap-backed DB-file reader. nil or
	// disabled on platforms without mmap support / when mmapSize==0.
	// See mmap_db.go.
	dbMmap *dbMmap

	// writerWalSlot is the writer's WAL reader slot number, stored here
	// so Close can release it when force-rolling back an abandoned WriteTx.
	// Written by BeginWrite before pager.beginWrite() (which stores
	// pagerWriter atomically), so it is visible to Close after observing
	// pagerWriter via state.Load() (Go memory model: sequenced-before →
	// happens-before the atomic store, synchronized-with the atomic load).
	writerWalSlot int

	// BEGIN ENCRYPTION
	// codec, when non-nil, encrypts pages before file/WAL writes and
	// decrypts them after reads. Installed once at Open and immutable
	// thereafter. Safe for concurrent use across the writer and readers.
	codec Codec
	// codecScratch is a reusable page-sized scratch buffer used on the
	// writer side (initNewDB, getPageWriter, wal.writeFrame) to hold
	// ciphertext while the source plaintext stays live in the pcache.
	// Allocated once in installCodec; reused for the pager's lifetime.
	// Safe to share because all three users are writer-serialized
	// (single-writer invariant). Reader paths cannot use this buffer
	// because multiple read transactions may run concurrently.
	// Modeled after SQLCipher's codec_ctx->buffer (crypto_impl.c).
	codecScratch []byte
	// codecAEAD holds the nonce/AAD scratch for writer-side codec calls.
	// Heap-allocated as part of the pager struct; passed by pointer so
	// the crypto/cipher.AEAD interface calls don't force per-call escape.
	codecAEAD aeadScratch
	// END ENCRYPTION
}

// savepointState captures the state needed to rollback to a savepoint.
type savepointState struct {
	id        int
	schemaSeq uint64            // pager.schemaSeq as the savepoint opened
	pages     map[uint32][]byte // pgno -> copy of page data before modification
	dbSize    uint32
	// walHdr captures the WAL frame count + cumulative checksums at savepoint
	// time. Only three fields of the hdr are consulted on rollback:
	//   - mxFrame: truncate-back target for spill frames
	//   - aFrameCksum[0], aFrameCksum[1]: running checksum chain restoration
	// The remaining fields (nPage, salt, aCksum, isInit, ...) match the
	// enclosing transaction's hdr and are stored for completeness/debugging
	// only; rollbackToSavepoint does not read them. This widening from the
	// earlier scalar `walFrame/walCksum1/walCksum2` triplet keeps the
	// savepoint's WAL snapshot a peer of the tx-level walHdr — see
	// rollbackToSavepoint in pager.go.
	walHdr WalIndexHdr
	header dbHeader // snapshot of database header at savepoint time (fix 9.3)
}

// newPager creates a new pager for the given database path.
// purgeable controls whether the page cache can evict pages (false for InMemory databases).
// DRIFT: no mxPgno / SQLITE_FULL max-page-count guard in page getters See docs/btree/NOTES.md#drift-8-max-page-count-sqlite-full-enforcement-absent
func newPager(path string, pageSize uint32, cacheSize int, purgeable bool) *pager {
	p := &pager{
		path:     path,
		pageSize: pageSize,
		// useSlab defaults to false; set by btree.Open from Options.UsePageSlab.
		writerCache: newPcache(int(pageSize), cacheSize, purgeable),
		// cellData and [][]byte scratch entries hold pointers into recycled
		// buffers; clear them on put so stale headers do not pin backing
		// arrays in the GC (see scratchPool.clearOnPut).
		cellSliceScratch: scratchPool[cellData]{clearOnPut: true},
		keyScratch:       scratchPool[[]byte]{clearOnPut: true},
	}
	p.writerCache.xStress = p.pagerStress
	return p
}

// cellScratchMax bounds how many cell buffers / cellData slices the pager
// retains in its scratch free-lists. The balance path's peak concurrent demand
// is NB sibling buffers (nbMaxOut covers the gathered run plus output pages); a
// couple of spares absorb the rewriteParentAfterBalance parent read overlapping
// a cascade up the tree. Retained RAM is bounded by cellScratchMax*pageSize.
const cellScratchMax = nbMaxOut + 3

// takeCellBuf removes and returns a reusable cell buffer from the free-list
// whose capacity is >= minCap. Returns nil if none qualifies (the caller then
// allocates its own, which recycleCellBuf folds back into the pool). The caller
// owns the returned slice until it recycles it.
func (p *pager) takeCellBuf(minCap int) []byte {
	return p.cellBufScratch.take(minCap)
}

// readDBPage fills buf with the contents of pgno from the DB file.
// Tries the mmap fetcher first; on miss (disabled, or offset outside
// the current window), falls back to ReadAt. Matches SQLite's
// getPageMMap → getPageNormal gate (pager.c:5670-5710).
//
// Callers preserve the legacy ReadAt error semantics: short reads
// past EOF return the underlying io.ErrUnexpectedEOF / fs error from
// ReadAt; the mmap path returns nil on success because the slice is
// exactly len(buf) (checked in dbMmap.fetch).
func (p *pager) readDBPage(pgno uint32, buf []byte) error {
	if p.file == nil {
		return fmt.Errorf("btree: db file closed")
	}
	offset := int64(pgno-1) * int64(p.pageSize)

	if p.dbMmap.enabled() {
		if p.dbMmap.readAt(buf, offset) {
			return nil
		}
		// Miss: mapping not yet created or offset beyond current
		// window. Try a remap to cover this page, then retry.
		need := offset + int64(len(buf))
		if err := p.dbMmap.remap(need); err == nil {
			if p.dbMmap.readAt(buf, offset) {
				return nil
			}
		} else if debugTrace {
			// Silent mmap failure loses the fast path in production;
			// log it under debug so operators can diagnose.
			trace("readDBPage: dbMmap.remap(%d) failed: %v", need, err)
		}
		// Still a miss (mapping cap reached or mmap failed). Fall
		// through to ReadAt — matches SQLite's "continue accessing
		// using xRead()" pattern (os_unix.c:5579-5582).
	}

	_, err := p.file.ReadAt(buf, offset)
	return err
}

// recycleCellBuf returns a byte buffer to the pager's free-list for reuse. If
// the pool is full it keeps the larger buffers (replacing the smallest when the
// incoming one is bigger), so the pool converges on page-content-sized buffers
// and never grows past cellScratchMax entries.
func (p *pager) recycleCellBuf(buf []byte) {
	p.cellBufScratch.put(buf)
}

// takeCellSlice removes and returns a reusable cellData slice from the
// free-list whose capacity is >= minCap. Returns nil if none qualifies (the
// caller then allocates its own, which recycleCellSlice folds back into the
// pool).
func (p *pager) takeCellSlice(minCap int) []cellData {
	return p.cellSliceScratch.take(minCap)
}

// recycleCellSlice returns a cellData slice to the pager's free-list for reuse.
// Clears all entries first (clearOnPut) to release references to cellBuf data,
// preventing stale slice headers from pinning old buffers in the GC. When the
// pool is full it keeps the larger slices, bounded at cellScratchMax entries.
func (p *pager) recycleCellSlice(s []cellData) {
	p.cellSliceScratch.put(s)
}

// initCellScratch (re-)seeds the cell-scratch free-list. It pre-allocates
// nbSiblings page-content-sized buffers so the very first balance does not have
// to make() its gathered-sibling buffers; the pool then self-tunes within the
// cellScratchMax bound. Called from the pager init / re-open paths where the
// usable page size is known. Replaces the former single-buffer pre-allocation.
func (p *pager) initCellScratch() {
	p.cellBufScratch.reset()
	p.cellSliceScratch.reset()
	p.szScratch.reset()
	p.keyScratch.reset()
	p.pgnoScratch.reset()
	for i := 0; i < nbSiblings; i++ {
		p.cellBufScratch.put(make([]byte, 0, p.usableSize_))
	}
}

// open opens the database file, initializes the WAL, and recovers if needed.
func (p *pager) open() (err error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.inMemory {
		// In-memory database: no file on disk.
		// Create masterStore to hold checkpointed page data (replaces the DB file).
		p.master = &masterStore{pages: make(map[uint32][]byte)}
		return p.initNewDB()
	}

	f, err := osOpenFile(p.path, os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		return err
	}
	p.file = f

	// Release the file/mmap/WAL on any error after this point. Open() returns
	// the error to its caller and discards this pager, so without explicit
	// cleanup the opened fds leak: a leaked *os.File is closed by the GC
	// finalizer at an arbitrary later time, and on Linux that close can land on
	// an fd the runtime has since recycled to an unrelated file — corrupting it
	// (observed as spurious "bad file descriptor" errors in later operations).
	defer func() {
		if err != nil {
			if p.dbMmap != nil {
				_ = p.dbMmap.unmap()
				p.dbMmap = nil
			}
			if p.wal != nil {
				_ = p.wal.close(false)
				p.wal = nil
			}
			if p.file != nil {
				_ = p.file.Close()
				p.file = nil
			}
			if p.registryKey != "" {
				openDBs.CompareAndDelete(p.registryKey, p)
				p.registryKey = ""
			}
		}
	}()

	// Register in openDBs now, with the fd open and nothing locked. SQLite
	// registers the inode at the same point (findInodeInfo in fillInUnixFile
	// on unixOpen's path, os_unix.c:6138) and hangs the shm node off that
	// entry, so only the first connection per inode runs the DMS election
	// (unixOpenSharedMemory, os_unix.c:4973). A second same-process open is
	// refused here, before a DB-file lock, the WAL open and the shm attach:
	// record locks are per process, so a second attacher would win the
	// election against the live handle, truncate its wal-index and, on
	// closing its shm fd, drop every record lock this process holds on it.
	// The refusal leaves p.registryKey empty: the entry belongs to the live
	// handle, and the deferred cleanup must not remove it. An open still in
	// progress holds its entry too, so a concurrent same-process open is
	// refused rather than raced. The value is this pager: a delete removes
	// only the owner's entry (see rekeyRegistry and close).
	//
	// The key is the fd's identity (dev,ino) from this first stat, as in
	// SQLite, except for an empty file on a volume that reports a wrong
	// inode for it (macOS msdos and exfat, SQLite ticket #3260): that
	// handle is keyed by its absolute path until the file has content and
	// rekeyRegistry moves it to the inode — at the create/existing decision
	// below or after initNewDB writes page 1, before any WAL open. Every
	// open on such a volume takes unstableOpenMu for its key stat and store,
	// and a path-keyed handle keeps it until its re-key, so the move from
	// path to inode is atomic to the others: an opener that stats after the
	// creator wrote page 1 waits for the re-key and is refused by inode.
	// DRIFT: SQLite writes a byte before its fstat on such volumes ('S' opens its header, os_unix.c:1553-1576, and unixFileSize reads a size of 1 as 0, os_unix.c:4029); quarrydb's header does not start that way and a 1-byte file would not read as empty, so the empty file is keyed by path under a mutex instead. See docs/btree/NOTES.md#drift-2026-10-15-1-empty-file-registry-key-is-the-path
	abs, err := filepath.Abs(p.path)
	if err != nil {
		return fmt.Errorf("btree: cannot resolve path: %w", err)
	}
	unstable := emptyFileInodeUnstable(f)
	if unstable {
		unstableOpenMu.Lock()
		p.unstableLocked = true
		defer p.releaseUnstable()
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	key := registryKey(fi, abs, unstable)
	if _, loaded := openDBs.LoadOrStore(key, p); loaded {
		return ErrDatabaseOpen
	}
	p.registryKey, p.registryPath = key, abs
	if key != abs {
		p.releaseUnstable()
	}

	// Initialize the optional mmap reader. No syscalls here — the
	// underlying syscall.Mmap is deferred until the first fetch() to
	// match SQLite's lazy initialization in unixFetch (os_unix.c:5727).
	p.dbMmap = newDBMmap(f, p.mmapSize)

	// Acquire a DB-file flock, held for the lifetime of this pager and released
	// when p.file is closed.
	//
	// Multi-process mmap mode takes a SHARED lock: concurrent processes are
	// allowed and coordinated through the mmap'd -shm; any closer upgrading to
	// exclusive BUSY-retries while we hold shared, serializing shm unlink against
	// new-opener races (SQLite's sqlite3PagerSharedLock + wal.c:2508 invariant).
	//
	// In-process mode uses heap-backed, process-local SHM and is therefore
	// single-process only, so it takes an EXCLUSIVE lock instead — a second
	// opener in another process is rejected with a clear error rather than
	// silently corrupting via a separate heap SHM. A second handle in this
	// process is refused at registration above; on Windows, where keys are
	// paths, another spelling of this file fails here instead.
	// (In-memory already returned above, so here p.inProcess implies file-backed.)
	if !p.inProcess {
		for attempt := 0; attempt < 100; attempt++ {
			lockErr := acquireSharedDBLock(f)
			if lockErr == nil {
				break
			}
			if !errors.Is(lockErr, ErrBusy) {
				_ = f.Close()
				p.file = nil
				return fmt.Errorf("btree: acquire DB-file shared lock: %w", lockErr)
			}
			if attempt == 99 {
				_ = f.Close()
				p.file = nil
				return fmt.Errorf("btree: DB-file lock still busy after retries (peer mid-close?)")
			}
			time.Sleep(10 * time.Millisecond)
		}
	} else {
		if lockErr := acquireExclusiveDBLock(f); lockErr != nil {
			if errors.Is(lockErr, ErrBusy) {
				// A same-process second open was refused at registration
				// above: a busy exclusive lock is held by another process
				// (or, on Windows, by another spelling of this file).
				return ErrInProcessLocked
			}
			return fmt.Errorf("btree: acquire DB-file exclusive lock: %w", lockErr)
		}
	}

	info, err := f.Stat()
	if err != nil {
		return err
	}

	// A path-keyed handle whose file has content by now (another process
	// created it) joins it by inode here, before either branch opens the WAL.
	if err := p.rekeyRegistry(); err != nil {
		return err
	}
	if p.registryKey != p.registryPath {
		p.releaseUnstable()
	}

	if info.Size() == 0 {
		// New database - initialize. initNewDB writes page 1 to the file
		// (and fdatasyncs), so re-stat once afterwards to capture the
		// identity of the now-materialized inode. Cheap: one extra Stat on
		// the create path only.
		if err := p.initNewDB(); err != nil {
			return err
		}
		if info2, err := f.Stat(); err == nil {
			p.openDev, p.openIno, p.openIdentOK = statIdentity(info2)
		}
		return nil
	}

	// Existing database - reuse the already-fetched info (no extra syscall)
	// to capture the file identity for the close-time databaseIsUnmoved guard.
	p.openDev, p.openIno, p.openIdentOK = statIdentity(info)

	// Existing database - read header
	readSize := p.pageSize
	if readSize == 0 {
		readSize = DefaultPageSize
	}
	buf := make([]byte, readSize)
	n, err := f.ReadAt(buf, 0)
	if err != nil && n < dbHeaderSize {
		return fmt.Errorf("btree: failed to read database header: %w", err)
	}

	if err := p.header.deserialize(buf[:dbHeaderSize]); err != nil {
		return err
	}

	// VersionValidFor integrity sentinel: when non-zero, must equal
	// FileChangeCount — a divergence means a writer crashed mid-update
	// and the header on disk is half-new / half-old. Treat
	// VersionValidFor==0 as "not initialized by this writer" (legacy
	// DBs, pre-P3.3 test fixtures) and skip the check rather than
	// reject. Matches SQLite's defensive-read-only interpretation.
	if p.header.VersionValidFor != 0 && p.header.VersionValidFor != p.header.FileChangeCount {
		return fmt.Errorf("%w: VersionValidFor=%d FileChangeCount=%d", ErrCorrupt, p.header.VersionValidFor, p.header.FileChangeCount)
	}

	// Validate the on-disk header page size, mirroring C lockBtree
	// (btree.c:3377-3385): it must be a power of two within
	// [MinPageSize, MaxPageSize], else SQLITE_NOTADB. The on-disk size is
	// adopted as authoritative below (p.pageSize = p.header.PageSize), so
	// reject a corrupt/non-DB value here instead of trusting it into the
	// engine.
	if p.header.PageSize < MinPageSize || p.header.PageSize > MaxPageSize ||
		(p.header.PageSize&(p.header.PageSize-1)) != 0 {
		return fmt.Errorf("%w: invalid on-disk page size %d", ErrCorrupt, p.header.PageSize)
	}

	// Reconcile the on-disk page size against the process-global page buffer
	// pool. Open already keyed the pool to opts.PageSize (db.go), so this
	// returns ErrPageBufferPoolSizeMismatch when the on-disk size differs;
	// propagate it rather than draw mis-sized buffers from the shared pool.
	// (C allocates per-pager pTmpSpace/PCache at the file's actual page size,
	// pager.c:5016-5028, and so never mixes sizes the way this pool would.)
	if err := initPageBufferPool(p.header.PageSize); err != nil {
		return err
	}

	p.pageSize = p.header.PageSize
	p.usableSize_ = int(p.pageSize) - int(p.header.ReservedSpace)
