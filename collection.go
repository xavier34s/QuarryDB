package quarrydb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/anyenc/anyencutil"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// Collection represents a collection of documents.
//
// A handle is shared by every caller that opens the collection and serves
// transactions at different snapshots. Each operation works with the schema
// of the transaction it runs in: the indexes that transaction has, under the
// name it has. A transaction that does not have the collection — it began
// before the collection was created, or the collection was dropped or
// replaced since — gets ErrCollectionNotFound. A schema change made in a
// write transaction — a collection or index created or dropped, a rename —
// is that transaction's own until it commits: every other caller, and the
// accessors that take no context, have the committed schema.
type Collection interface {
	// Name returns the committed name of the collection: a rename made in an
	// open write transaction shows once it commits.
	Name() string

	// PrimaryKey returns the document field used as this collection's primary key.
	PrimaryKey() string

	// FindId finds a document by its ID.
	// Returns the document or an error if the document is not found.
	FindId(ctx context.Context, id any) (Doc, error)

	// FindIdWithParser finds a document by its ID. Uses provided anyenc parser.
	// Returns the document or an error if the document is not found.
	FindIdWithParser(ctx context.Context, p *anyenc.Parser, id any) (Doc, error)

	// Find returns a new Query object with given filter
	Find(filter any) Query

	// Aggregate returns a new aggregation query for the given MongoDB-style
	// pipeline (an array of stages like $match, $group, $sort, $unwind, ...).
	Aggregate(pipeline any) AggQuery

	// Insert inserts multiple documents into the collection.
	// Returns an error if the insertion fails.
	Insert(ctx context.Context, docs ...*anyenc.Value) (err error)

	// UpdateOne updates a single document in the collection.
	// Provided document must contain an id field
	// Returns an error if the update fails.
	UpdateOne(ctx context.Context, doc *anyenc.Value) (err error)

	// UpdateId updates a single document in the collection with provided modifier
	// Returns a modify result or error.
	UpdateId(ctx context.Context, id any, mod query.Modifier) (res ModifyResult, err error)

	// UpsertOne inserts a document if it does not exist, or updates it if it does.
	// Returns the ID of the upserted document or an error if the operation fails.
	UpsertOne(ctx context.Context, doc *anyenc.Value) (err error)

	// UpsertId updates a single document or creates new one
	// Returns a modify result or error.
	UpsertId(ctx context.Context, id any, mod query.Modifier) (res ModifyResult, err error)

	// DeleteId deletes a single document by its ID.
	// Returns an error if the deletion fails.
	DeleteId(ctx context.Context, id any) (err error)

	// Count returns the number of documents in the collection.
	// Returns the count of documents or an error if the operation fails.
	Count(ctx context.Context) (count int, err error)

	// CreateIndex creates a new index.
	// Returns an error if index exists or the operation fails.
	CreateIndex(ctx context.Context, info ...IndexInfo) (err error)

	// EnsureIndex ensures an index exists on the specified fields.
	// Returns an error if the operation fails.
	EnsureIndex(ctx context.Context, info ...IndexInfo) (err error)

	// DropIndex drops an index by its name: ErrIndexNotFound for none of
	// that name, ErrIterOpen while an iterator of the transaction is open
	// on the collection.
	DropIndex(ctx context.Context, indexName string) (err error)

	// GetIndexes returns a list of indexes on the collection: range indexes
	// followed by full-text indexes (a full-text Len is the number of indexed
	// documents). Vector indexes are not listed yet. The list is the
	// committed one: an index created or dropped in an open write
	// transaction shows once it commits.
	GetIndexes() (indexes []Index)

	// CompactVectorIndex rebuilds the named vector index from its live vectors,
	// reclaiming nodes and storage left behind by deletes and replaces (which only
	// tombstone). It is synchronous and holds the write lock for the rebuild;
	// prefer a maintenance window for large indexes. No-op when nothing is
	// reclaimable or for a brute-force index. Returns ErrIndexNotFound if absent,
	// ErrIterOpen while an iterator of the transaction is open on the collection.
	CompactVectorIndex(ctx context.Context, indexName string) error

	// Stats returns the storage footprint of the collection: document count,
	// stored and uncompressed sizes, compression ratio and per-index sizes.
	// It scans the whole collection and is intended for diagnostics.
	Stats(ctx context.Context) (CollectionStats, error)

	// Rename renames the collection. In the renaming transaction the old
	// name is free from here on; the handle keeps working under the new
	// name, for everyone once the rename commits.
	Rename(ctx context.Context, newName string) (err error)

	// Drop drops the collection. Later operations through the handle fail
	// with ErrCollectionClosed: in the dropping transaction at once, for
	// everyone once the drop commits. A rollback leaves the handle as it
	// was. Refused with ErrIterOpen while an iterator of the transaction
	// is open on the collection.
	Drop(ctx context.Context) (err error)

	// ReadTx starts a new read-only transaction. It's just a proxy to db object.
	// Returns a ReadTx or an error if there is an issue starting the transaction.
	ReadTx(ctx context.Context) (ReadTx, error)

	// WriteTx starts a new read-write transaction. It's just a proxy to db object.
	// Returns a WriteTx or an error if there is an issue starting the transaction.
	WriteTx(ctx context.Context) (WriteTx, error)

	// Close releases the handle: later operations through it fail with
	// ErrCollectionClosed. A handle a write transaction changed the schema
	// through, or ran a query.Modifier of, is released once that change or
	// operation commits or rolls back — with the transaction, or with a
	// savepoint that encloses it — and stays open if the collection is
	// opened again before that.
	Close() error
}

// newCollection makes the handle of the collection name and loads its schema
// through tx, the view the caller opens it in: a read snapshot, or the open
// write transaction's own view (a collection created earlier in it). The
// caller registers the handle and installs the version, or keeps it for its
// transaction alone (see resolveSlow).
func newCollection(db *db, name string, tx *btree.ReadTx) (*collection, *collSchema, error) {
	c := &collection{db: db, openName: name}
	// The sketches are about to be read: as of the epoch before that.
	c.sketchSeen.Store(db.sketchEpoch.Load())
	s, err := c.loadSchema(tx, name, nil)
	if err != nil {
		return nil, nil, err
	}
	return c, s, nil
}

type collection struct {
	// head is the current committed schema version, nil while none is
	// installed: the newest state this process knows. The open write
	// transaction's own changes are in its log until its commit installs
	// them (txSchema). Which transactions it serves is resolve's business.
	// Read lock-free; replaced by compare-and-swap under c.mu, and by the
	// commit (txSchema.install).
	head atomic.Pointer[collSchema]
	db   *db

	compression Compression // 0 = use db default

	// openName is the name the handle was opened under: what the collection
	// is called while no version is installed.
	openName string

	// identity identifies the collection this handle stands for: the coll:
	// record value (the catalog token) followed by the data namespace's root
	// page, fixed at the first load (identify); empty until then. A view
	// that has another collection under the name — dropped and recreated,
	// or renamed away and created anew — does not have this one
	// (loadSchema). The token moves with a rename; the root is the second
	// check for the entries of old files that share one token. The registry
	// knows a collection by it, besides its name (db.byIdentity).
	identity string
	dataRoot uint32

	// since is the cookie the handle is proven from: the epoch's known at
	// the moment it entered the registry, or the cookie of the commit this
	// process was publishing then (db.sinceNow), or the one a created
	// collection commits with. A schema change of this process to the
	// collection went through an earlier handle if its cookie is at or
	// below since, and through this one otherwise — so a version loaded by
	// a transaction older than since may miss a change nothing here will
	// ever tell it of, and is never installed (resolveSlow). Set under db.mu
	// before the handle is reachable.
	since uint32

	// primaryKey is the document field whose value is the btree key. Resolved
	// once at the first load (default "id") and never mutated after, so the
	// data and query paths read it lock-free.
	primaryKey string

	// sketchReadBuf is reused scratch for decoding persisted sketch bytes during
	// the advisory reload (reloadSketch). Only touched under c.mu, so a single
	// per-collection buffer is safe and keeps the stale-reload path from
	// allocating a fresh read buffer per index.
	sketchReadBuf []byte

	// sketchSeen is the db.sketchEpoch the sketches of this handle were last
	// brought up to (refreshSketches).
	sketchSeen atomic.Uint64

	// pinned counts the entries of the open write transaction's schema log
	// that reference this handle (txSchema.log): its creation, each schema
	// change made through it, and the mark a verb leaves when it changes
	// the schema or runs a modifier (logPin).
	// While it is non-zero the handle stays the collection's one registered
	// handle. A second one — built from the writer's view or from the
	// committed one — would not follow the transaction's outcome: its
	// changes are installed on this handle at the commit, and a commit of
	// this process verifies no handle (see schemaEpoch).
	//
	// SQLite keeps one in-memory schema per connection, resets it when a
	// transaction that changed it rolls back (sqlite3RollbackAll,
	// OP_Savepoint), and under shared cache prepares no statement on
	// another connection while the changes are uncommitted (prepare.c,
	// sqlite3BtreeSchemaLocked). What goes stale all the same it detects:
	// every statement checks the schema cookie and the schema generation it
	// was prepared with (OP_Transaction). A handle carries no such check,
	// so a second one must not come to exist; other users get this handle
	// instead of an error, as they would without the Close().
	//
	// Guarded by db.mu.
	pinned int
	// logLast is one past the index of this handle's last entry in the open
	// write transaction's schema log (txSchema.log), 0 while it has none:
	// how the writer finds its version of the handle without a scan.
	// Writer-owned, like the log.
	logLast int

	// sketchDirty and ftsDirty record membership in db.sketchDirty and
	// db.ftsDirty; writer-owned like the lists.
	sketchDirty bool
	ftsDirty    bool

	// modifiers is the modifiers of this collection running right now
	// (runModifier). Read inside a write scope (writable), where the one
	// live write transaction of the db is the caller's: a count above zero
	// there is the caller's own modifier.
	modifiers atomic.Int32

	// closePending records a Close() that waits for pinned to reach zero
	// (db.unpinLocked). An open that hands this handle to a caller in between
	// clears it (db.handOut). Written under db.mu.
	closePending atomic.Bool

	closed atomic.Bool
	mu     sync.Mutex
}

// cur returns the head: the committed schema as this process last saw it;
// nil while no version is installed. The write path and the schema changes
// resolve the handle in their transaction instead.
func (c *collection) cur() *collSchema {
	return c.head.Load()
}

// answersFor reports that the handle stands for a live collection called
// name as far as this process has verified: a head of the current
// generation under that name. For the callers that have no transaction to
// resolve in; anything else is resolved through a short read.
func (c *collection) answersFor(name string) bool {
	if c.closed.Load() {
		return false
	}
	s := c.head.Load()
	return s != nil && s.gen.Load() == c.db.epoch.Load().gen && s.name == name
}

// loadIndexes returns the head's range-index set. Lock-free; the slice is
// immutable.
func (c *collection) loadIndexes() []*index {
	if s := c.cur(); s != nil {
		return s.indexes
	}
	return nil
}

// loadFtsIndexes returns the head's full-text index set (lock-free).
func (c *collection) loadFtsIndexes() []*ftsIndex {
	if s := c.cur(); s != nil {
		return s.ftsIndexes
	}
	return nil
}

// markSketchDirty lists the collection in db.sketchDirty. Writer only.
func (c *collection) markSketchDirty() {
	if !c.sketchDirty {
		c.sketchDirty = true
		c.db.sketchDirty = append(c.db.sketchDirty, c)
	}
}

// markFtsDirty lists the collection in db.ftsDirty. Writer only.
func (c *collection) markFtsDirty() {
	if !c.ftsDirty {
		c.ftsDirty = true
		c.db.ftsDirty = append(c.db.ftsDirty, c)
	}
}

// loadVectorIndexes returns the head's vector-index set (lock-free).
func (c *collection) loadVectorIndexes() []*vectorIndex {
	if s := c.cur(); s != nil {
		return s.vindexes
	}
	return nil
}

func (c *collection) Name() string {
	if s := c.committed(); s != nil {
		return s.name
	}
	// Gone: the name it had.
	if s := c.cur(); s != nil {
		return s.name
	}
	return c.openName
}

func (c *collection) PrimaryKey() string {
	return c.primaryKey
}

// validatePrimaryKey checks a primary-key field name: non-empty, no "$" prefix,
// and a single top-level field (no "." path separators).
func validatePrimaryKey(s string) error {
	if s == "" {
		return fmt.Errorf("quarrydb: primary key field is empty")
	}
	if strings.HasPrefix(s, "$") {
		return fmt.Errorf("quarrydb: invalid primary key field name: %s", s)
	}
	if strings.HasPrefix(s, "-") {
		// A leading '-' is parsed by Sort as a descending marker, so the
		// natural-order fast path could never recognize such a field.
		return fmt.Errorf("quarrydb: primary key field must not start with '-': %s", s)
	}
	if strings.Contains(s, ".") {
		return fmt.Errorf("quarrydb: primary key must be a single top-level field: %s", s)
	}
	return nil
}

// compressionDisabled returns whether compression is disabled for this collection.
// Per-collection setting takes priority; falls back to db-wide config.
func (c *collection) compressionDisabled() bool {
	switch c.compression {
	case NoCompression:
		return true
	case S2:
		return false
	default:
		return c.db.config.DisableCompression
	}
}

// newItem wraps a document value, validating that it carries this collection's
// primary-key field and that the pk value is not an array. Returns
// ErrDocWithoutId when the field is absent and ErrArrayPrimaryKey when it is an
// array. Every write path (insert, update, upsert, index backfill) constructs
// items here, so the array ban holds for all data written by this version;
// pure read paths do not re-check (see ErrArrayPrimaryKey).
func (c *collection) newItem(val *anyenc.Value) (item, error) {
	objVal, err := val.Object()
	if err != nil {
		return item{}, err
	}
	pkVal := objVal.Get(c.primaryKey)
	if pkVal == nil {
		return item{}, ErrDocWithoutId
	}
	if pkVal.Type() == anyenc.TypeArray {
		return item{}, ErrArrayPrimaryKey
	}
	return item{val: val}, nil
}

// appendId appends the marshaled primary-key value of val to dst. The field is
// always present here because items are validated on construction.
func (c *collection) appendId(dst []byte, val *anyenc.Value) []byte {
	idVal := val.Get(c.primaryKey)
	if idVal == nil {
		panic("document without primary key")
	}
	return idVal.MarshalTo(dst)
}

func (c *collection) FindId(ctx context.Context, docId any) (doc Doc, err error) {
	return c.FindIdWithParser(ctx, &anyenc.Parser{}, docId)
}

func (c *collection) FindIdWithParser(ctx context.Context, p *anyenc.Parser, docId any) (doc Doc, err error) {
	if err = c.alive(); err != nil {
		return
	}
	buf := c.db.syncPool.GetDocBuf()
	defer c.db.syncPool.ReleaseDocBuf(buf)

	buf.SmallBuf = anyenc.AppendAnyValue(buf.SmallBuf[:0], docId)
	if ctx.Value(ctxKeyTx) == nil {
		return c.findIdOwnTx(p, buf)
	}

	err = c.db.doReadTx(ctx, func(tx *btree.ReadTx) (err error) {
		s, err := c.resolve(tx)
		if err != nil {
			return err
		}
		buf.DocBuf, err = tx.AppendValue(s.ns, buf.SmallBuf, buf.DocBuf[:0])
		if err != nil {
			if errors.Is(err, btree.ErrKeyNotFound) {
				return ErrDocNotFound
			}
