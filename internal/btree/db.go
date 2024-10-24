package btree

// DB is the public API for the embedded key-value database.
// It manages namespaces, transactions, and the underlying pager/WAL.

import (
	// BEGIN ENCRYPTION
	"crypto/rand"
	// END ENCRYPTION
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
)

// openDBs tracks database files currently open in this process. It is the sole
// guard against same-process double-open corruption (two writers each believing
// they hold the exclusive WAL write lock): in-process SHM locks are
// instance-local, and a same-process second SHARED flock on the DB file also
// succeeds, so neither backstops this. SQLite coordinates same-process opens
// through a process-global unixInodeInfo keyed by (dev,ino) (os_unix.c:1282-1349);
// quarrydb forbids them instead, but must key on the same FILE IDENTITY rather
// than a lexical path so that the same inode reached via a symlink, hardlink,
// bind-mount, or distinct mount path is recognised as already-open. See
// registryKey for how the key is derived.
//
// pager.open registers the handle as soon as the DB fd is open and before it
// takes any lock, opens the WAL or attaches the shm — the point of SQLite's
// findInodeInfo in fillInUnixFile (os_unix.c:6138); the comment there has why
// the order matters. pager.close removes the entry after the fd is closed.
var openDBs sync.Map

// openRegistryKey returns the key under which a database file is tracked in
// openDBs. It prefers FILE IDENTITY (device, inode) over the lexical path so
// that the same physical file opened under two different spellings (symlink,
// hardlink, bind-mount, …) collides in the registry, matching SQLite's
// (dev,ino) unixInodeInfo keying.
//
// It falls back to the lexical canonical path (filepath.Abs) when no inode is
// available — a brand-new file that os.Stat cannot yet see, a platform with no
// portable (dev,ino) (Windows/wasm), or a VFS-injected FileInfo. Those cases
// keep the previous lexical behaviour and never break in-memory/VFS opens.
func openRegistryKey(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("btree: cannot resolve path: %w", err)
	}
	if fi, statErr := os.Stat(path); statErr == nil {
		if key, ok := fileIdentityKey(fi); ok {
			return key, nil
		}
	}
	return abs, nil
}

// registryKey derives the openDBs key from an open file's FileInfo: its
// identity (dev,ino), as SQLite's findInodeInfo does from its first fstat,
// else the given absolute path — where no identity exists (Windows/wasm, a
// VFS handle), and for an empty file when emptyByPath is set (pager.open:
// a volume that reports a wrong inode for it).
func registryKey(fi os.FileInfo, fallback string, emptyByPath bool) string {
	if fi != nil && (fi.Size() > 0 || !emptyByPath) {
		if key, ok := fileIdentityKey(fi); ok {
			return key
		}
	}
	return fallback
}

// emptyFileInodeUnstable reports whether the volume holding f reports a
// wrong inode for a zero-size file (macOS msdos and exfat volumes, SQLite
// ticket #3260). A variable so tests can model such a volume.
var emptyFileInodeUnstable = platformEmptyFileInodeUnstable

// unstableOpenMu serializes, within this process, every open on such a
// volume from its key stat until its entry is keyed by inode: what SQLite's
// unixBigLock does around findInodeInfo, held there across the 'S' write
// and fsync too.
var unstableOpenMu sync.Mutex

// Options configures the database.
type Options struct {
	CacheSize int // Maximum number of cached pages (default: 2000)

	// AutoCheckpointAfter is the number of WAL frames after which an
	// automatic passive checkpoint is triggered. 0 means use default (10000).
	// Ignored when DisableAutoCheckpoint is true.
	AutoCheckpointAfter int

	// MaxReaders is the maximum number of concurrent read transactions per DB.
	// Each reader holds a private pcache with up to CacheSize pages that
	// persist across transactions (matching SQLite's per-connection cache).
	// Total reader cache memory per DB is bounded by
	// MaxReaders * CacheSize * PageSize.
	// Default: 4.
	MaxReaders int

	// MmapSize enables mmap-backed reads of the database file up to the
	// given byte limit. Zero disables mmap (reads use pread via ReadAt).
	// Values > 0 allocate a shared mapping of min(DBsize, MmapSize)
	// bytes; reads falling within the mapping memcpy from it instead of
	// issuing pread. Writes still go through WriteAt and are coherent
	// via the OS unified page cache. Matches SQLite's PRAGMA mmap_size
	// (sqlitec/src/os_unix.c:4240 SQLITE_FCNTL_MMAP_SIZE).
	//
	// Linux/darwin + amd64/arm64 only; no-op on other platforms.
	//
	// SAFETY: enabling trades a small perf win for SIGBUS-crash tail
	// risk on file-shrink / device-removal events (USB unplug, iCloud
	// eviction, NFS timeout). Go cannot recover from SIGBUS; the whole
	// process dies. Only enable on stable local storage. Do NOT enable
	// on mobile / networked filesystems / cloud sync paths. See
	// quarrydb.Config.MmapSize for the full rationale.
	MmapSize int64

	PageSize uint32 // Page size in bytes (default: 4096)

	// DisableAutoCheckpoint disables auto-checkpoint entirely (manual Checkpoint() only).
	DisableAutoCheckpoint bool

	// InProcess uses heap-backed shared memory for the WAL index instead of
	// mmap'd files with POSIX fcntl locks. Faster, but restricts access to a
	// single OS process. Equivalent to SQLite's PRAGMA locking_mode=EXCLUSIVE
	// (WAL_HEAPMEMORY_MODE): SHM locks become no-ops, memory barriers are
	// skipped, and no .db-wal-shm file is created.
	//
	// Forced to true automatically on platforms without mmap SHM support
	// (e.g. Windows) and when InMemory is true.
	InProcess bool

	// NoCommitSync skips fdatasync on WAL commit. WAL frames are still written
	// to the WAL file on disk, but durability is deferred until checkpoint.
	// Equivalent to SQLite's PRAGMA synchronous=NORMAL in WAL mode:
	//   - false (default) = synchronous=FULL  — fsync every WAL commit
	//   - true            = synchronous=NORMAL — fsync only on checkpoint
	NoCommitSync bool

	// InMemory keeps the entire database in memory with no files on disk.
	// WAL frames are stored in a heap-backed slice (memFrames) instead of
	// being written to a WAL file. Checkpoint moves frames into the in-memory
	// page cache (which is made non-purgeable so pages are never evicted).
	// The database does not survive process crashes.
	//
	// When InMemory is true, InProcess and NoCommitSync are forced to true
	// automatically (heap SHM, no fsync — both meaningless for in-memory).
	// The path argument to Open is ignored and can be any string.
	InMemory bool

	// UsePageSlab opts this DB into the global pre-allocated page buffer slab.
	// The slab must be initialized beforehand via ConfigPageCache (btree) or
	// InitPageBuffer (quarrydb). When false (default), page buffers use
	// sync.Pool, matching SQLite's default malloc-based allocation.
	UsePageSlab bool

	// BEGIN ENCRYPTION
	// Checksum, when true, installs a no-encryption page-checksum codec
	// (XXH3-128 trailer, 16 bytes per page). Mutually exclusive with
	// Key and Codec — combining them returns an error from Open.
	// Conceptually mirrors SQLite's cksumvfs extension. See
	// docs/btree/specs/integrity.md.
	Checksum bool

	// Key enables page-level AES-256-GCM encryption when non-nil.
	// Accepted forms:
	//   - len 32: raw AES-256 key, used directly (no KDF).
	//   - any other len: treated as a passphrase; PBKDF2-HMAC-SHA256 derives
	//     a 32-byte key using the file's salt and KDFIterations rounds.
	// An empty slice (len 0) is rejected with an error; use nil for "no
	// encryption".
	Key []byte

	// KDFIterations controls PBKDF2 cost. Ignored when Key is a raw
	// 32-byte key. Zero means DefaultKDFIterations (256,000). Use lower
	// values only in tests.
	KDFIterations int

	// CipherType selects the built-in cipher when Key is set. Zero value
	// (CipherAES256GCM) is the default. See CipherType constants for the
	// available options.
	CipherType CipherType

	// Codec, when non-nil, replaces the built-in cipher with a caller-
	// provided implementation (e.g. HSM-backed). When both Key and Codec
	// are set, Codec wins and Key/CipherType are ignored. Callers own the
	// codec's lifetime and must supply an implementation safe for
	// concurrent use.
	Codec Codec

	// OnIntegrityError, if non-nil, is fired by the installed codec
	// (cksum or AEAD) on every per-page integrity failure. Same hook
	// for both modes. Runs on the I/O goroutine; must not block.
	OnIntegrityError func(pgno uint32, inner error)
	// END ENCRYPTION
}

// BEGIN ENCRYPTION

// CipherType selects a built-in AEAD for page encryption.
type CipherType string

const (
	// CipherAES256GCM is AES-256 in Galois/Counter Mode. Hardware-accelerated
	// on modern amd64/arm64 via AES-NI (~5 GB/s). Per-page overhead: 32 bytes
	// (12-byte nonce + 16-byte tag, rounded to 32 for block alignment).
	// Default choice for disk-backed databases.
	CipherAES256GCM CipherType = ""

	// CipherChaCha20Poly1305 is ChaCha20 with Poly1305 authentication.
	// Constant-time in pure software without requiring hardware support.
	// Per-page overhead: 32 bytes. Competitive with AES-GCM on non-AES-NI
	// hardware; slightly slower on AES-NI hardware.
	CipherChaCha20Poly1305 CipherType = "chacha20-poly1305"

	// CipherXChaCha20Poly1305 is the extended-nonce variant of ChaCha20-
	// Poly1305. Uses a 24-byte nonce which makes random-nonce collision
	// vanishingly improbable even at astronomical write rates. Per-page
	// overhead: 48 bytes. Recommended only for workloads exceeding ~2^32
	// page writes per key.
	CipherXChaCha20Poly1305 CipherType = "xchacha20-poly1305"
)

// newCodecFromType constructs a codec of the selected type from a 32-byte key.
// CipherAES256GCM is the zero value (""), so no-CipherType-set == AES-GCM.
func newCodecFromType(ct CipherType, key []byte) (Codec, error) {
	switch ct {
	case CipherAES256GCM:
		return NewAESCodec(key)
	case CipherChaCha20Poly1305:
		return NewChaCha20Poly1305Codec(key)
	case CipherXChaCha20Poly1305:
		return NewXChaCha20Poly1305Codec(key)
	default:
		return nil, fmt.Errorf("btree: unknown CipherType %q", ct)
	}
}

// END ENCRYPTION

// DefaultOptions returns default database options.
func DefaultOptions() Options {
	return Options{
		PageSize:            DefaultPageSize,
		CacheSize:           defaultCacheSize,
		AutoCheckpointAfter: AutoCheckpointThreshold,
	}
}

// BEGIN ENCRYPTION

// buildCodec constructs the Codec from Options. Returns (nil, nil) when no
// encryption is configured. Input modes:
//   - Options.Codec set: used as-is.
//   - Options.Key set with len == KeyLen: raw AES-256 key, used directly.
//   - Options.Key set with any other non-zero length: treated as a passphrase,
//     derived via PBKDF2 using the supplied salt and KDFIterations.
//   - Options.Key set with length 0: rejected.
//
// buildCodec constructs the Codec for the resolved mode. `useCksum` is the
// caller's effective checksum decision (file-state-authoritative on reopen,
// opts.Checksum on new DBs). buildCodec rejects combining checksum mode with
// explicit AEAD configuration, but is otherwise mechanical.
func buildCodec(opts Options, salt []byte, useCksum bool) (Codec, error) {
	if opts.Codec != nil {
		if useCksum {
			return nil, fmt.Errorf("btree: Options.Checksum cannot be combined with Options.Codec")
		}
		return opts.Codec, nil
	}
	if opts.Key != nil {
		if useCksum {
			return nil, fmt.Errorf("btree: Options.Checksum cannot be combined with Options.Key")
		}
		if len(opts.Key) == 0 {
			return nil, fmt.Errorf("btree: Options.Key is empty (use nil for no encryption)")
		}
		var raw []byte
		if len(opts.Key) == KeyLen {
			raw = opts.Key
		} else {
			raw = DeriveKey(opts.Key, salt, opts.KDFIterations)
		}
		return newCodecFromType(opts.CipherType, raw)
	}
	if useCksum {
		return newCksumCodec(), nil
	}
	return nil, nil
}

// readInitialHeader opens the file at path and reads the database header.
// Returns ErrNotExist if the file doesn't exist (distinguished by callers).
// Returns ErrCorrupt if the file exists but is shorter than dbHeaderSize.
func readInitialHeader(path string) (dbHeader, error) {
	var h dbHeader
	f, err := osOpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return h, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return h, err
	}
	if info.Size() == 0 {
		return h, errEmptyFile
	}
	buf := make([]byte, dbHeaderSize)
	if _, err := f.ReadAt(buf, 0); err != nil {
		return h, err
	}
	if err := h.deserialize(buf); err != nil {
		return h, err
	}
	return h, nil
}

// errEmptyFile signals that the target path exists but is a freshly-created
// (zero-byte) file. Not exported — used only as a control-flow signal inside
// Open.
var errEmptyFile = errors.New("btree: empty file")

// END ENCRYPTION

// DB represents an open database.
type DB struct {
	mu              sync.RWMutex
	writeMu         sync.Mutex // serializes write transactions
	pager           *pager
	path            string
	opts            Options
	closing         atomic.Bool // set to reject new transactions
	closed          atomic.Bool // set when Close() is actually called
	writerLocksDone atomic.Bool // CAS guard: writer lock cleanup (endRead+RUnlock+Unlock) runs exactly once
	closeOnce       sync.Once   // guards closing closeCh

	// Namespace root pages are stored in a master table on page 1.
	// Format: each cell in the master B-tree maps namespace name -> root page number (4 bytes).
	masterBT *btree

	// Local counter cache for multi-process staleness detection.
	// Accessed atomically: written by Commit (under writeMu + mu.RLock)
	// and read by BeginRead/BeginWrite (under mu.RLock). Since both
	// paths hold mu.RLock (not exclusive), atomics are required.
	localFileChangeCounter atomic.Uint32
	localSchemaCookie      atomic.Uint32

	// dataVersion is a monotonically increasing counter incremented on every
	// write commit. Used by persistent reader caches to detect staleness:
	// when a cache's dataVersion differs from the current DB value, the cache
	// is cleared. Unlike walMaxFrame, this counter never wraps around after
	// checkpoint restart. Matches SQLite's pPager->iDataVersion (pager.c:1776).
	dataVersion atomic.Uint64

	// snapCounters holds the page-1 counters of the last snapshot whose
	// counters were read or written here (see snapCountersMemo).
	snapCounters snapCountersMemo
	// commitHook is the committing transaction's OnCommitted callback while
	// its commit is inside the pager, and published the header that commit
	// made visible, if it is a synthesized one. Writer-owned.
	commitHook   func(fileChangeCounter, schemaCookie uint32)
	published    WalIndexHdr
	hasPublished bool

	readTxPool  sync.Pool
	writeTxPool sync.Pool

	// readerCaches is a GC-stable pool of per-reader pcache instances.
	// Unlike sync.Pool, this channel survives GC cycles, so reader caches
	// (including their pFree buffers) persist across transactions. This
	// matches SQLite's model where PCache persists for the pager's lifetime.
	// Capacity is MaxReaders (same as readerSem).
	readerCaches    chan *pcache
	readerCacheSize int // max(CacheSize/10, 50)

	// readerSem limits the number of concurrent read transactions.
	// Buffered channel with capacity MaxReaders; BeginRead sends, Rollback receives.
	readerSem chan struct{}
	// closeCh is closed when the DB is shutting down, unblocking any
	// goroutines waiting on readerSem in BeginRead.
	closeCh chan struct{}

	// lastAutoCheckpointErr stores the most recent non-nil error from
	// tx.pager.tryCheckpoint() during auto-checkpoint. Allows monitoring
	// code to detect silent failures (disk full, permissions, etc.) that
	// the auto-checkpoint path otherwise swallows. Reads/writes are
	// atomic via atomic.Value. Nil means "no error seen since open".
	lastAutoCheckpointErr atomic.Value

	// lastWriterUnwindErr records a failure of the writer panic-unwind
	// cleanup itself (see LastWriterUnwindError). Same wrapping as
	// lastAutoCheckpointErr.
	lastWriterUnwindErr atomic.Value
}

// autoCheckpointResult wraps the result of an auto-checkpoint attempt
// so atomic.Value can hold a nil error without tripping its typed-nil
// panic.
type autoCheckpointResult struct{ err error }

// LastAutoCheckpointError returns the error from the most recent
// auto-checkpoint attempt, or nil if the last attempt succeeded (or
// auto-checkpoint has never run since this DB was opened). Use this
// for monitoring / health checks — the auto-checkpoint itself is
// best-effort and its errors are otherwise not surfaced to callers.
func (db *DB) LastAutoCheckpointError() error {
	v := db.lastAutoCheckpointErr.Load()
	if v == nil {
		return nil
	}
	r, _ := v.(autoCheckpointResult)
	return r.err
}

// LastWriterUnwindError returns the error recorded when a writer's
// panic-unwind cleanup (pager.unwindWriter, run while a Commit/Rollback panic
// propagates) itself failed, or nil. A non-nil value means the WAL writer
// state may not have been fully released — treat the database handle as
// unhealthy and restart. It is a monitoring surface, like
// LastAutoCheckpointError: the original panic already propagated to the
// caller and must not be masked by the secondary failure.
func (db *DB) LastWriterUnwindError() error {
	v := db.lastWriterUnwindErr.Load()
	if v == nil {
		return nil
	}
	r, _ := v.(autoCheckpointResult)
	return r.err
}

// releaseWriterLocks is THE writer-lock teardown, shared by Commit, Rollback
// and Close: exactly once per write transaction (the writerLocksDone CAS —
// Close may race a finishing writer), it runs pre (the panic-unwind discard,
// may be nil), releases the writer's WAL read slot, runs post (the
// auto-checkpoint, may be nil), and releases db.mu.RLock + db.writeMu.
//
// The mutex releases are DEFERRED: once the CAS is consumed, Close's rescue
// path can never fire again, so a panic in pre/endRead/post re-leaking the
// locks would be permanent — the exact bug class this function exists to end.
// A panic there now propagates with the mutexes released. Reports whether
// this call won the CAS.
func (db *DB) releaseWriterLocks(pager *pager, slot int, pre, post func()) bool {
	if !db.writerLocksDone.CompareAndSwap(false, true) {
		return false
	}
	defer db.writeMu.Unlock()
	defer db.mu.RUnlock()
	if pre != nil {
		pre()
	}
	pager.endRead(slot)
	if post != nil {
		post()
	}
	return true
}

// writerUnwind returns the panic-unwind discard step for releaseWriterLocks:
// pager.unwindWriter behind a shield. The shield does NOT swallow silently —
// a secondary failure here means the WAL write lock may still be held
// (blocking every future writer in every process), so it is recorded for
// monitoring (LastWriterUnwindError) while the ORIGINAL panic, which the
// caller is unwinding with, stays the one that propagates.
func (db *DB) writerUnwind(pager *pager) func() {
	return func() {
		defer func() {
			if r := recover(); r != nil {
				db.lastWriterUnwindErr.Store(autoCheckpointResult{
					err: fmt.Errorf("btree: writer panic-unwind cleanup failed (WAL writer state may be leaked): %v", r),
				})
			}
		}()
		pager.unwindWriter()
	}
}

// Open opens or creates a database at the given path.
func Open(path string, opts Options) (*DB, error) {
	if opts.PageSize == 0 {
		opts.PageSize = DefaultPageSize
	}
	if opts.PageSize < MinPageSize || opts.PageSize > MaxPageSize {
		return nil, errors.New("btree: invalid page size")
	}
	// Page size must be a power of 2
