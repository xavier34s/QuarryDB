package quarrydb

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// txVersion numbers transactions and savepoints: a handle tells its own
// from the one its pooled state serves next by it. 64 bits: at 2^32 the
// numbers would come round within a day of writes, and a handle of an
// ended transaction would pass for one of the transaction reusing its
// state.
var txVersion atomic.Uint64

func newTxVersion() uint64 {
	if ver := txVersion.Add(1); ver != 0 {
		return ver
	} else {
		return txVersion.Add(1)
	}
}

// WriteTx represents a read-write transaction.
type WriteTx interface {
	// ReadTx is embedded to provide read-only transaction methods.
	ReadTx
	// Rollback rolls back the transaction.
	// Returns an error if the rollback fails.
	Rollback() error

	// SetModified marks the transaction as having made modifications
	// used internally for sentinel mechanism
	SetModified()
	// markModified is SetModified for a caller inside a call on the transaction.
	markModified()

	// schemaLog is the transaction's uncommitted schema changes; see
	// txSchema. Unexported: DDL-internal.
	schemaLog() *txSchema

	// The stack of open savepoints; see commonTx.savepoints. savepointEnded
	// returns the savepoint enclosing sp, nil for the outermost.
	// Unexported: savepoint-internal.
	savepointOpened(sp *savepointTx)
	savepointEnded(sp *savepointTx) *savepointTx
}

// ReadTx represents a read-only transaction.
type ReadTx interface {
	// Context returns the context associated with the transaction.
	Context() context.Context

	// Commit commits the transaction.
	// Returns an error if the commit fails.
	Commit() error

	// Done returns true if the transaction is completed (committed or rolled back).
	Done() bool

	btreeReadTx() *btree.ReadTx
	btreeWriteTx() *btree.WriteTx
	instanceId() string
	dbRef() *db

	// A call on the transaction begins and ends; see txHandle.enter. The
	// call that ends the transaction, or a savepoint, begins with enterEnd.
	enter()
	enterEnd() error
	exit()

	// A user callback the current call runs begins and ends, and how many
	// are running; see txHandle.enter.
	callbackBegin()
	callbackEnd()
	callbackDepth() int32

	// The open iterators that hold cursors on the transaction; see
	// commonTx.iters. Unexported: iterator-internal.
	iterOpened(pi *planIterator)
	iterClosed(pi *planIterator)

	// The transaction's savepoint mark, and the trip of the iterators that
	// moved since the savepoint with mark opened; see commonTx.spSeq.
	// Unexported: iterator- and savepoint-internal.
	savepointMark() uint64
	tripItersFrom(mark uint64)

	// Whether an open iterator of the transaction reads the collection
	// whose data tree is root; see commonTx.iterOpenOn.
	iterOpenOn(root uint32) bool
}

// commonTx is a transaction's pooled state (db.txPool): what the handles of
// one transaction share, and what a later transaction of the db takes over
// once this one ended. A handle tells the two apart by version, and it
// reads nothing else of a transaction that may have ended — its call
// counters and its context are the handle's own (txHandle).
//
// One goroutine at a time: what a transaction holds — the page cache of
// its btree tx, the full-text buffers, the schema log, the savepoint stack
// — is built for one caller, and every call
// made on it — an operation run with its context, a savepoint's, its
// commit or rollback, a method of an iterator — begins and ends as a call
// on its handle (txHandle.enter). Calls nest: a user callback the library
// runs — a query.Modifier — may call back into the transaction through its
// context, and the helpers of a call reach it through the context that
// marks the transaction held (heldTx). What the operation running the
// modifier holds — the collection's schema and document it loaded, the
// btree tx, the scope its writes land in — the modifier must not pull
// away or layer over: a write to that collection (collection.writable),
// an end of the transaction or of a savepoint (enterEnd), and a savepoint
// of its own (db.WriteTx) are refused. SQLite refuses the same while a
// write statement runs — SAVEPOINT, RELEASE and COMMIT fail with "SQL
// statements in progress" (vdbe.c OP_Savepoint, OP_AutoCommit) — and lets
// a ROLLBACK or ROLLBACK TO through, aborting the statements in progress
// (sqlite3RollbackAll, sqlite3BtreeTripAllCursors), which this refuses
// instead: the modifier returns an error to fail its operation. Two calls
// at once, from
// two goroutines, are a misuse the handle detects the way the runtime
// detects concurrent map writes: best effort, with a panic
// (ErrTxConcurrentCalls); an end waits the other call out instead.
type commonTx struct {
	db      *db
	readTx  *btree.ReadTx
	writeTx *btree.WriteTx
	version atomic.Uint64

	// schema is the transaction's own schema state (txSchema), reached
	// through the btree transaction's Aux slot, which holds the commonTx,
	// for the resolve of every operation. For a write transaction its log
	// holds the uncommitted DDL: the writes later
	// in the same tx see and maintain an index or collection created earlier
	// in it through the log, nothing else does until the commit installs
	// it, and a rollback — full, failed-commit, or to a savepoint
	// (savepointTx records a mark) — discards the scope's entries. Writer
	// state: mutated under the btree write lock.
	schema txSchema

	// savepoints is the stack of open savepoints, outermost first. A
	// savepoint that ends takes the savepoints opened inside it with it —
	// SQLite destroys every savepoint nested inside the one a RELEASE or
	// ROLLBACK TO names (vdbe.c, OP_Savepoint). One that is no longer on
	// the stack is gone (savepointTx.ended): its btree savepoint id may
	// name another savepoint by now, and its log mark cuts the log at a
	// position that pairs nothing. Single-writer state, like the log.
	savepoints []*savepointTx

	// sketches is the indexes whose live sketch the commit persisted
	// (persistSketches): settled as the commit becomes visible
	// (settleSketches), left flagged by a commit that does not.
	sketches []*index
	// committed is onCommitted bound once (db.pooledTx): a method value
	// escapes, and a commit that persisted sketches would allocate it every
	// time. schemaChange is what the commit told the callback beyond the
	// sketches: the btree tx changed the schema (schemaCommitted).
	committed    func(fileChangeCounter, schemaCookie uint32)
	schemaChange bool
	// modified: atomic, as SetModified is public and a handle of an ended
	// transaction may still call it while the commit reads it.
	modified atomic.Bool

	// iters is the open iterators that hold cursors on the transaction —
	// pinned pages of its btree tx. The transaction's end trips them
	// (tripIters) before the btree tx ends: the pages are released with the
	// transaction, and an iterator closed later touches none of them. SQLite
	// trips the cursors of a transaction it rolls back
	// (sqlite3BtreeTripAllCursors); a commit with cursors open it refuses,
	// or turns into a read transaction the cursors go on in. A savepoint's
	// rollback trips the ones that moved inside its scope (tripItersFrom).
	iters []*planIterator

	// spSeq counts the savepoints opened on the transaction: the mark a
	// savepoint takes as it opens (savepointTx.mark), and an iterator as it
	// is opened or moves (planIterator.mark). An iterator was opened or
	// moved inside a savepoint's scope — while it, or a savepoint nested in
	// it, was the one opened last — iff its mark is at least the
	// savepoint's: the savepoint's rollback trips exactly those
	// (tripItersFrom). They stand on pages the rollback discards, or
	// restores to a state they never saw; the ones that last moved before
	// the savepoint opened stand on pages it restores to what they saw, or
	// leaves alone, and go on. SQLite trips the write cursors of a ROLLBACK
	// TO and saves the read ones to re-seek (sqlite3BtreeTripAllCursors,
	// saveAllCursors); a cursor here has no position to save.
	spSeq uint64
}

func (tx *commonTx) savepointOpened(sp *savepointTx) {
	tx.spSeq++
	sp.mark = tx.spSeq
	tx.savepoints = append(tx.savepoints, sp)
}

// savepointEnded pops the savepoint and every savepoint opened inside it,
// marking each as ended. The nested ones hand their sketch images down,
// innermost first, so sp holds what its own end restores or hands on. Returns
// the savepoint enclosing sp, nil for the outermost.
func (tx *commonTx) savepointEnded(sp *savepointTx) (enclosing *savepointTx) {
	i := slices.Index(tx.savepoints, sp)
	if i < 0 {
		return nil
	}
	for k := len(tx.savepoints) - 1; k > i; k-- {
		inner := tx.savepoints[k]
		inner.ended.Store(true)
		inner.releaseImages(tx.savepoints[k-1])
	}
	sp.ended.Store(true)
	clear(tx.savepoints[i:])
	tx.savepoints = tx.savepoints[:i]
	if i > 0 {
		return tx.savepoints[i-1]
	}
	return nil
}

func (tx *commonTx) iterOpened(pi *planIterator) {
	pi.mark = tx.spSeq
	tx.iters = append(tx.iters, pi)
}

func (tx *commonTx) iterClosed(pi *planIterator) {
	if i := slices.Index(tx.iters, pi); i >= 0 {
		tx.iters = slices.Delete(tx.iters, i, i+1)
	}
}

// tripIters releases the pages the open iterators hold, as the transaction
// ends: inside the call that ends it, before its btree tx ends.
func (tx *commonTx) tripIters() {
	for _, pi := range tx.iters {
		pi.trip(ErrTxIsUsed)
	}
	clear(tx.iters)
	tx.iters = tx.iters[:0]
}

func (tx *commonTx) savepointMark() uint64 {
	return tx.spSeq
}

// tripItersFrom releases the pages held by the iterators opened or moved
// since the savepoint with mark opened, as it is rolled back: inside the
// call that rolls it back, before the btree savepoint is.
func (tx *commonTx) tripItersFrom(mark uint64) {
	tx.iters = slices.DeleteFunc(tx.iters, func(pi *planIterator) bool {
		if pi.mark < mark {
			return false
		}
		pi.trip(ErrIterRolledBack)
		return true
	})
}

// iterOpenOn reports an open iterator of the transaction on the collection
// whose data tree is root — opened and not yet closed, advanced or not: a
// schema change that frees the collection's trees — Drop, DropIndex,
// CompactVectorIndex — is refused while one is (collection.droppable).
// The iterator's cursors stand on those trees, or are created on them at
// its next move; an aggregation's $lookup reads them through its inner
// iterator's transaction (collQuery.lookupSource). SQLite's OP_Destroy
// refuses while any other statement of the connection is running
// (SQLITE_LOCKED, vdbe.c; a statement counts from its first step to its
// end): with autovacuum a drop can move the root of another table; the
// pages freed here are the dropped trees' own, so an iterator on another
// collection goes on.
func (tx *commonTx) iterOpenOn(root uint32) bool {
	for _, pi := range tx.iters {
		if pi.s.ns.RootPage() == root {
			return true
		}
	}
	return false
}

func (tx *commonTx) schemaLog() *txSchema {
	return &tx.schema
}

// journalSketch takes the pre-image of idx's live sketch onto the innermost
