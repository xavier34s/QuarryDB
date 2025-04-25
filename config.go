package quarrydb

import (
	"runtime"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/durability"
	"github.com/xavier34s/QuarryDB/v2/internal/vindex"
)

// InitPageBuffer pre-allocates a global pool of nPages page-sized buffers.
// Must be called before opening any databases that use UseGlobalPageBuffer.
// Mirrors sqlite3_config(SQLITE_CONFIG_PAGECACHE). Call once at process startup.
//
// Example: InitPageBuffer(4096, 5000) pre-allocates ~20MB of page buffers.
func InitPageBuffer(pageSize, nPages int) {
	btree.ConfigPageCache(pageSize, nPages)
}

// SetVectorBuildConcurrency bounds the worker goroutines used to BUILD and
// COMPACT vector (HNSW) indexes — the only place quarrydb uses internal
// parallelism. It is a single process-wide budget shared by every vector index
// in the process, so many simultaneous builds/compactions cannot oversubscribe
// the CPU. n <= 0 (the default) uses GOMAXPROCS; set it low (e.g. 1–2) on
// constrained or many-database deployments. It does NOT affect search,
// insert/update/delete, or any non-vector operation.
//
// Like InitPageBuffer this is a process-global setting, not per-database: call
// it once at process startup, before opening databases.
func SetVectorBuildConcurrency(n int) {
	if n <= 0 {
		n = runtime.GOMAXPROCS(0)
	}
	vindex.SetBuildConcurrency(n)
}

// Config provides the configuration options for the database.
type Config struct {
	// SyncPoolElementMaxSize defines maximum size of buffer that can be returned to the syncpool
	// default value is 2MiB
	SyncPoolElementMaxSize int

	// AutoCheckpointAfter overrides the default WAL auto-checkpoint threshold (10000 frames).
	// Only used when DisableAutoCheckpoint is false. 0 means use default.
	AutoCheckpointAfter int

	// CacheSize overrides the default per-DB page cache size (in pages,
	// default 5000). Primarily for tests that need to force pagerStress /
	// cache-spill behavior at low data volumes. Zero means use the default.
	CacheSize int

	// ReadConcurrency caps the number of concurrent read transactions. Reads
	// beyond this many serialize on a semaphore, so on a multi-core host a low cap
	// throttles concurrent Find/$text throughput. Each live reader holds its own
	// page cache (≈ CacheSize × PageSize), created lazily, so peak reader RAM is
	// ReadConcurrency × that — only realized under actual concurrent load. Zero
	// means the default, max(NumCPU-1, 4), which scales with the host while staying
	// modest on small devices.
	ReadConcurrency int

	// CommitSync forces fsync on every WAL commit (like SQLite synchronous=FULL in WAL mode).
	// When false (default), fsync is deferred to checkpoint time, which reduces write latency
	// at the cost of losing the last committed transaction(s) on power loss.
	CommitSync bool

	// DisableAutoCheckpoint disables WAL auto-checkpoint entirely.
	// When true, checkpoint must be triggered manually or via durability auto-flush.
	DisableAutoCheckpoint bool

	// InMemory keeps the entire database in memory with no files on disk.
	// The database does not survive process crashes. When true, InProcess
	// and CommitSync=false are forced on automatically.
	// The path argument to Open is ignored and can be any string (e.g. ":memory:").
	InMemory bool

	// DisableCompression disables S2 compression for document values.
	// By default, objects larger than 256 bytes are compressed with S2.
	DisableCompression bool

	// UseGlobalPageBuffer opts this DB into the global pre-allocated page
	// buffer pool. The pool must be initialized beforehand via InitPageBuffer.
	// When false (default), page buffers use sync.Pool (GC-managed, like
	// SQLite's default malloc mode).
	UseGlobalPageBuffer bool

	// ContinueOnIntegrityError, when true, lets reads of corrupt pages
	// return their (potentially garbage) bytes instead of erroring with
	// ErrPageIntegrity. The OnIntegrityError callback still fires —
	// only the error-return is suppressed. Mirror of cksumvfs's
	// `PRAGMA checksum_verification = OFF`.
	//
	// Default (false) is the safe choice: corrupt pages cause reads to
	// fail, callers see the error, app halts or recovers. Enable only
	// for forensic dumps where you'd rather read garbage than not be
	// able to read at all.
	//
	// Honored only in checksum mode. AEAD-encrypted databases ignore
	// this flag (disabling AEAD verification would return attacker-
	// controlled plaintext, defeating the cipher).
	ContinueOnIntegrityError bool

	// MmapSize enables mmap-backed reads of the database file up to the
	// given byte limit. Zero (default) disables mmap — reads use pread
	// via ReadAt, same behavior as before this feature existed.
	// Matches SQLite's PRAGMA mmap_size. Linux/darwin + amd64/arm64
	// only; no-op on other platforms.
