package quarrydb

import (
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// Iterator represents an iterator over query results.
//
// Writing the iterated collection through the same write transaction while
// the iterator is open (inserting, updating or deleting documents mid-loop)
// never corrupts the store. A scan the plan drives with a cursor — a full
// scan, an index scan, in the plan's order — goes on from the key it stood
// on, as a cursor of the same SQLite connection does: the current document
// deleted, the scan continues with its successor; a document inserted ahead
// of the position is visited, one inserted behind it is not; a write that
// moves a document within the scan's order — an update of an indexed field
// under an index scan — can make the scan visit the document again at its
// new place, or miss it. A plan that collects its result before yielding
// it — a sort the planner runs in memory, a $knn probe — yields what it
// collected: a document inserted since is not visited, one deleted since
// makes its Doc fail with ErrDocNotFound. The $knn search over the vector
// index collects its candidates the same way and skips one deleted since:
// it yields the first k that remain, fewer once they run out. Doc returns
// the document as Next read it. To mutate every matched document once,
// collect the ids during iteration and mutate after Close — quarrydb's
// own Query.Update/Delete do exactly that internally — or use those verbs
// directly. Through the same transaction, Drop, DropIndex and
// CompactVectorIndex of the collection fail with ErrIterOpen until the
// iterator is closed, advanced or not: they free the trees it reads.
//
// An Iterator belongs to one goroutine at a time. Opened with the context
// of a transaction, its methods are calls on the transaction (see
// commonTx), and once the transaction has ended Next and Doc fail with
// ErrTxIsUsed. Once a savepoint that was open as the iterator was opened or
// last moved is rolled back, they fail with ErrIterRolledBack; an iterator
// that last moved before the savepoint opened goes on. A write that fails
// rolls back a savepoint of its own: an iterator a query.Modifier moved
// while the write ran ends with it.
type Iterator interface {
	// Next advances the iterator to the next document.
	Next() bool

	// Doc returns the current document.
	Doc() (Doc, error)

	// Distance returns the vector distance of the current document to the query
	// for a vector search (smaller is closer). It returns 0 for non-vector
	// queries.
	Distance() float32

	// Score returns the BM25 relevance score of the current document for a $text
	// search (larger is more relevant). It returns 0 for non-fts queries.
	Score() float64

	// Err returns any error encountered during the lifetime of the iterator.
	Err() error

	// Close closes the iterator and releases any associated resources.
	Close() error
}

// planIterator wraps a qplanner.Plan to implement the public Iterator interface.
type planIterator struct {
	tx ReadTx
	// shared is tx when other callers can reach it — the transaction the
	// context carries — for the call each method begins on it (see
	// commonTx); nil for the iterator's own read transaction. The
	// transaction knows the iterator (iterOpened) until Close, and trips it
	// as it ends.
	shared ReadTx
	closed bool
	// tripped: the cursors' pages went with the transaction's end, or with
	// the rollback of a savepoint the iterator moved inside (trip); the
	// methods report tripErr, and Close leaves the cursors alone. Atomic:
	// Doc reads it outside a call when the document is the iterator's own
	// memory.
	tripped atomic.Bool
	tripErr error
	// mark is the transaction's savepoint mark as the iterator was opened
	// or last moved (iterOpened, savepointMark): the savepoints whose
	// rollback trips it are the ones opened by then and still open
	// (commonTx.spSeq).
	mark uint64
	// s is the schema version the plan was compiled against, resolved for tx.
	s          *collSchema
	err        error
	plan       *qplanner.Plan
	buf        *syncpool.DocBuffer
	qb         *queryBuilder
	data       qplanner.CursorSource
	dataCursor *btree.Cursor
	docId      []byte
	dedup      qplanner.DocDedup // lazy-allocated when upstream emits multiKey=true
	distArena  anyenc.Arena      // _distance re-injection on the post-sort re-fetch path
}
