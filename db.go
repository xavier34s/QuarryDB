package quarrydb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/durability"
	"github.com/xavier34s/QuarryDB/v2/internal/durability/sentinel"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

const systemNamespace = "_system"

// DB represents a document-oriented database.
type DB interface {
	// CreateCollection creates a new collection with the specified name.
	// Returns the created Collection or an error if the collection already exists.
	// Possible errors:
	// - ErrCollectionExists: if the collection already exists.
	CreateCollection(ctx context.Context, collectionName string, opts ...CollectionOptions) (Collection, error)

	// OpenCollection opens an existing collection with the specified name.
	// With a transaction in ctx the collection is looked up in that
	// transaction's view.
	// Returns the opened Collection or an error if the collection does not exist.
	// Possible errors:
	// - ErrCollectionNotFound: if the collection does not exist.
	OpenCollection(ctx context.Context, collectionName string) (Collection, error)

	// Collection is a convenience method to get or create a collection.
	// It first attempts to open the collection, and if it does not exist, it creates the collection.
	// Returns the Collection or an error if there is an issue creating or opening the collection.
	Collection(ctx context.Context, collectionName string, opts ...CollectionOptions) (Collection, error)

	// GetCollectionNames returns a list of all collection names in the database.
	// Returns a slice of collection names or an error if there is an issue retrieving the names.
	GetCollectionNames(ctx context.Context) ([]string, error)

	// Stats returns the statistics of the database.
	// Returns a DBStats struct containing the database statistics or an error if there is an issue retrieving the stats.
	Stats(ctx context.Context) (DBStats, error)

	// QuickCheck performs a quick integrity check. If result not ok returns error.
	QuickCheck(ctx context.Context) (err error)

	// IntegrityCheck runs the full structural btree integrity check:
	// reachable-page coverage, orphan detection, freelist consistency,
	// overflow-chain validation, key ordering, and master-page consistency.
	// Returns nil if the database is structurally consistent, or an error
	// aggregating up to 100 issues found. More expensive than QuickCheck —
	// intended for stress tests and offline diagnostics, not normal opens.
	IntegrityCheck(ctx context.Context) (err error)

	// Flush perform checkpoint on the btree database
	// When waitIdleDuration > 0, wait for waitIdleTime since the last write tx got released
	Flush(ctx context.Context, waitIdleDuration time.Duration, mode FlushMode) error

	// Backup creates a backup of the database at the specified file path.
	// Returns an error if the operation fails.
	Backup(ctx context.Context, path string) (err error)

	// ReadTx starts a new read-only transaction.
	// Returns a ReadTx or an error if there is an issue starting the transaction.
	ReadTx(ctx context.Context) (ReadTx, error)

	// WriteTx starts a new read-write transaction.
	// Returns a WriteTx or an error if there is an issue starting the transaction.
	WriteTx(ctx context.Context) (WriteTx, error)

	// Close closes the database connection.
	// Returns an error if there is an issue closing the connection.
	Close() error

	// IntegrityMode reports the page-level integrity mode of this database
	// (none / checksum / AEAD).
	IntegrityMode() IntegrityMode

	// VerifyIntegrity walks every page and verifies its per-page integrity
	// tag (XXH3-128 trailer for cksum mode, AEAD auth tag for encrypted mode).
	// Plain DBs return IntegrityNone with zero pages scanned. Mismatches are
	// returned in IntegrityReport.Errors; the function only errors on I/O or
	// context cancellation. See IntegrityConfig.
	VerifyIntegrity(ctx context.Context) (IntegrityReport, error)
}

// DBStats represents the statistics of the database.
type DBStats struct {
	// CollectionsCount is the total number of collections in the database.
	CollectionsCount int

	// IndexesCount is the total number of indexes across all collections in the database.
	IndexesCount int

	// TotalSizeBytes is the total size of the database in bytes.
	TotalSizeBytes int

	// DataSizeBytes is the total size of the data stored in the database in bytes, excluding free space.
	DataSizeBytes int

	DirtyOnOpen             bool          // indicates we have sentinel file on open
	DirtyQuickCheckDuration time.Duration // time spent in quickcheck if dirty
}

// Open opens a database at the specified path with the given configuration.
// The config parameter can be nil for default settings.
// Returns a DB instance or an error.
func Open(ctx context.Context, path string, config *Config) (DB, error) {
	if config == nil {
		config = &Config{}
	}
	config.setDefaults()

	sPool := syncpool.NewSyncPool(config.SyncPoolElementMaxSize)

	ds := &db{
		instanceId:        anyenc.NewObjectID().Hex(),
		config:            config,
		syncPool:          sPool,
		openedCollections: make(map[string]Collection),
		byIdentity:        make(map[string]*collection),
	}

	var quickCheckNeeded bool
	ds.recoveryController, quickCheckNeeded = ds.createRecoveryController(ctx, path)

	cacheSize := config.CacheSize
	if cacheSize <= 0 {
		cacheSize = 5000
	}
	// Concurrent read transactions are bounded by a semaphore (each live reader
	// holds its own page cache). The default scales with the host — max(NumCPU-1,
	// 4) — so concurrent $text/Find reads aren't artificially serialized on a
	// multi-core machine, while staying modest on small devices. Reader caches are
	// created lazily up to this cap, so RAM follows actual concurrency, not the
	// cap. Override via Config.ReadConcurrency.
	readConcurrency := config.ReadConcurrency
	if readConcurrency <= 0 {
		readConcurrency = max(runtime.NumCPU()-1, 4)
	}
	// Page-level integrity is on by default for non-encrypted databases.
	// XXH3-128 trailer per page costs <1% on writes and is invisible on
	// reads. Encrypted databases get stronger integrity from the
	// cipher's AEAD tag, so the cksum codec is skipped there. File-state
	// is authoritative on reopen — existing plain DBs stay plain
	// regardless of this default.
	opts := btree.Options{
		PageSize:              4096,
		CacheSize:             cacheSize,
		MaxReaders:            readConcurrency,
		InProcess:             false,
		NoCommitSync:          !config.CommitSync,
		InMemory:              config.InMemory,
		DisableAutoCheckpoint: config.DisableAutoCheckpoint,
		AutoCheckpointAfter:   config.AutoCheckpointAfter,
		UsePageSlab:           config.UseGlobalPageBuffer,
		Key:                   config.Encryption.Passphrase,
		KDFIterations:         config.Encryption.KDFIterations,
		CipherType:            config.Encryption.CipherType,
		Codec:                 config.Encryption.Codec,
		MmapSize:              config.MmapSize,
		Checksum:              !config.Encryption.Enabled() && !config.InMemory,
	}
	if cb := config.OnIntegrityError; cb != nil {
		// Determine the kind discriminator at Open time. The actual codec
		// won't have been installed yet, so we compute mode from config:
		// encrypted → AEAD, otherwise → checksum (the cksum codec is the
		// only non-AEAD codec we install). InMemory has no on-disk codec.
		kind := IntegrityChecksumMismatch
		if config.Encryption.Enabled() {
			kind = IntegrityAEADAuthFail
		}
		opts.OnIntegrityError = func(pgno uint32, inner error) {
			cb(IntegrityError{PageNo: pgno, Kind: kind, Inner: inner})
		}
	}

	var err error
	if ds.btreeDB, err = btree.Open(path, opts); err != nil {
		if errors.Is(err, btree.ErrPageSlabNotInitialized) {
			return nil, ErrPageBufferNotInitialized
		}
		if errors.Is(err, btree.ErrSQLiteFormat) {
			return nil, ErrV1Database
		}
		return nil, err
	}
	// ContinueOnIntegrityError only applies to checksum mode. AEAD mode
	// ignores it by design (disabling AEAD verification would return
	// attacker-controlled plaintext); plain mode has nothing to verify.
	if config.ContinueOnIntegrityError {
		if c := ds.btreeDB.CksumCodec(); c != nil {
			c.SetVerify(false)
		}
	}
	_, cookie := ds.btreeDB.LocalCounters()
	ds.epoch.Store(&schemaEpoch{gen: 1, start: cookie, known: cookie})

	if err = ds.init(ctx); err != nil {
		_ = ds.recoveryController.Stop()
		_ = ds.btreeDB.Close()
		return nil, err
	}

	// Run QuickCheck if database was dirty
	if quickCheckNeeded {
		ds.dirtyOnOpen = true
		start := time.Now()
		quickCheckCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		if err := ds.QuickCheck(quickCheckCtx); err != nil {
			if ds.recoveryController != nil {
				_ = ds.recoveryController.Stop()
			}
			_ = ds.btreeDB.Close()
			return nil, fmt.Errorf("%w: %w", ErrQuickCheckFailed, err)
		}
		ds.dirtyQuickCheckDuration = time.Since(start)
		if ds.recoveryController != nil {
			ds.recoveryController.MarkCleanAfterCheck()
		}
	}

	// Start recovery controller after initialization
	if ds.recoveryController != nil {
		if err = ds.recoveryController.Start(); err != nil {
			_ = ds.btreeDB.Close()
			return nil, err
		}
	}

	// Bring range indexes older releases built up to the current format
	// before any handle exists (see upgradeIndexFormats); a settled file
	// skips the catalog walk. Runs with the recovery controller started: its
	// writes arm the dirty sentinel like any other. Only a cancelled ctx
	// fails here.
	if err = ds.upgradeIndexFormats(ctx); err != nil {
		if ds.recoveryController != nil {
			_ = ds.recoveryController.Stop()
		}
		_ = ds.btreeDB.Close()
		return nil, err
	}

	return ds, nil
}

type db struct {
	instanceId string

	config *Config

	btreeDB            *btree.DB
	systemNS           *btree.Namespace
	recoveryController *durability.Controller

	syncPool *syncpool.SyncPool

	// schemaGate serializes the end of a schema-changing commit against the
	// next write tx. btree WriteTx.Commit releases the global write lock
	// before it returns, and only then does the commit withdraw the cookie
	// it announced (observeCookie) when it published nothing, or discard
	// the schema log it did not publish: a writer beginning in that gap
	// would take another process's commit at the announced cookie for this
	// one's, or race the discard on the handles' marks. A tx that announced
	// or logged holds the gate across btree Commit + that; newWriteTx
	// passes through it once after acquiring the write lock. A tx whose log
	// is empty — no schema change, no modifier run (runModifier pins) —
	// skips it.
	// The rollback and savepoint paths need no gate: they discard the log
	// while the btree write lock is still held.
	schemaGate sync.Mutex

	// txPool holds the pooled state of this db's transactions (commonTx):
	// per db, so that a state's db never changes and a handle reads it
	// unsynchronized (usable).
	txPool sync.Pool

	openedCollections map[string]Collection
	// byIdentity holds the registered handles by the collection they stand
	// for (collection.identity): one collection has one handle, whatever
	// names transactions at different snapshots know it by — the one of an
	// older snapshot, or the one the open write tx just gave it. Under mu,
	// like openedCollections.
	byIdentity map[string]*collection

	// epoch is what this process knows of the schema cookie's history, and
	// ownCookie the cookie a commit of this process is producing right now
	// (flag in the high half); see schemaEpoch and observeCookie. settling
	// is that cookie (flag likewise) from the commit's first change to a
	// handle until the epoch is past it (commonTx.schemaCommitted); see
	// sinceNow.
	epoch     atomic.Pointer[schemaEpoch]
	ownCookie atomic.Uint64
	settling  atomic.Uint64
	// sketchEpoch counts the commits of other processes this one noticed:
	// each may have moved the sketches of any collection (see
	// collection.refreshSketches).
	sketchEpoch atomic.Uint64

	// sketchDirty and ftsDirty list the collections whose writer state the
	// end of a transaction has to visit: an index whose live sketch may hold
	// unpersisted deltas (index.sketchModified), and buffered full-text
	// postings (ftsIndex.pending). A collection joins when that state is
	// created, so begin, commit, rollback and savepoints visit only what was
	// written — the analog of SQLite's db->aVTrans, the virtual tables that
	// joined the transaction (vtab.c).
	//
	// ftsDirty is emptied whenever the whole list is flushed or discarded,
	// not at transaction end as aVTrans is: a verb in a long tx visits the
	// non-empty buffers only.
	//
	// sketchDirty is a superset: a commit persists the listed collections
	// and removes none; a collection leaves at the next write-tx begin,
	// which also rebases what a rollback left. SQLite drops such state at
	// rollback; here the committed sketch bytes are readable only once the
	// btree rollback has released the write lock.
	//
	// Writer-owned, no mutex: every access holds the btree write lock, or
	// schemaGate while a failed commit discards its log (newWriteTx passes
	// the gate before reading them). Nothing touches them after a btree
	// commit succeeded. A closed collection stays listed: postings buffered
	// before a Close() in mid-tx still flush at commit (guarded by
	// TestFtsPendingSurvivesCollectionCloseMidTx).
	sketchDirty []*collection
	ftsDirty    []*collection

	closed atomic.Bool

	dirtyOnOpen             bool
	dirtyQuickCheckDuration time.Duration
	mu                      sync.Mutex
}

func collKey(name string) []byte {
	return []byte("coll:" + name)
}

// newCatalogID returns a fresh identity token stored as the coll: record
// value and cached on the handle at init. It distinguishes a recreated
// same-named collection from the one a cached handle was opened against —
// the data-namespace root page alone is unreliable for that (an immediate
// drop+recreate typically gets the same root back from the freelist).
// renameCollection moves the value verbatim, so identity survives a rename.
// Legacy files store "1" for every collection; any post-fix recreate writes a
// fresh token, so the comparison still detects recreation of legacy entries.
func newCatalogID() []byte {
	id := make([]byte, 8)
	_, _ = rand.Read(id) // crypto/rand never fails on supported platforms
	return id
}

func collConfigKey(name string) []byte {
	return []byte("collcfg:" + name)
}

type collConfig struct {
	Compression Compression
	PrimaryKey  string
}

func indexKey(collName, indexName string) []byte {
	return []byte("idx:" + collName + ":" + indexName)
}

func sketchKey(collName, indexName string) []byte {
	return []byte("stat_data:" + collName + ":" + indexName)
}

// multikeyKey is the system-namespace key of an index's sticky multikey flag.
// Unlike the advisory sketch, this record is ANSWER-DETERMINING: it gates
// whether the planner may seek with tight (intersected) bounds, which silently
// drops docs if the index actually holds fan-out entries. It therefore lives
// in its own record (never inside the sketch blob), is written transactionally
// with the entries it describes, and defaults to "assume multikey" when
// absent (files created before the flag existed).
//
// Keyed by the index NAMESPACE name, unique among live namespaces.
// renameCollection re-keys this record in the SAME tx that renames the
// namespace itself, so key and namespace can never diverge — a rollback
// reverts both together, and because the re-key moves (delete+put) rather
// than copies, a rename cycle can never resurrect a stale record.
// createIndex overwrites the record for the namespace it just created, so
// even an orphan left by an incomplete cleanup can never be adopted by a new
// index.
func multikeyKey(nsName string) []byte {
	return []byte("idx_mk:" + nsName)
}

// multikeyKey record values. One byte: scalar-so-far (written at index
// creation, before backfill) or multikey (flipped by the first fan-out write,
// one-way — deletes never clear it because older snapshots may still hold the
// fanned-out entries; drop+recreate is the reset).
var (
	mkValScalar   = []byte{1}
	mkValMultiKey = []byte{2}
)

func indexKeyPrefix(collName string) string {
	return "idx:" + collName + ":"
}

// validateCollectionName rejects names that collide with the system namespace
// or a reserved namespace family — the collection's data namespace IS the raw
// name, so a name like "ix:x:y" could alias a derived index namespace.
//
// ":" inside a name is allowed: every catalog key family is prefixed
// ("coll:", "collcfg:", "idx:", "stat_data:", "idx_mk:"; "idx_format" is a
// single record) so families can't cross-collide, and the residual within-family ambiguity (collection "A:b"
// index "c" vs collection "A" index "b:c" both deriving ix:A:b:c) fails loudly
// with ErrNamespaceExists at index-create or rename time — it can never
// corrupt silently. Rejecting ":" would also strand pre-validation files whose
// collection names legally contain it.
// maxNameLen caps collection and index names. Derived namespace names embed
// both plus a family prefix/suffix (widest: fts "ftx:"+coll+":"+index+":vocab",
// +11 bytes), and a master-table cell must keep its 4-byte root value within
// maxLocalPayload(4096) = 1002, i.e. len(coll)+len(index) <= 987. 255 each
// leaves ample margin and matches common identifier limits.
const maxNameLen = 255

func validateCollectionName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name must not be empty", ErrInvalidCollectionName)
