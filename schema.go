package quarrydb

import (
	"encoding/binary"
	"errors"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// collSchema is one version of a collection's schema: its name, its data
// namespace and its index sets, all read from one catalog view. A version is
// immutable once resolved by anyone, but for gen; a change makes another
// version, so an operation that resolved one works with a complete
// generation — mirroring SQLite's whole-schema reload on a schema-cookie
// bump (a reader sees either the old or the new schema, never half-applied
// DDL).
//
// A version says for which transactions it holds (see collection.resolve):
// SQLite checks the schema of a connection against the cookie of the
// statement's own transaction and reloads it through that transaction on a
// mismatch (OP_Transaction, vdbe.c:4128-4190; sqlite3InitOne,
// prepare.c:257-293). A connection runs one transaction at a time, so one
// schema is enough there. Here one handle serves many transactions at
// different snapshots: the current version is shared by those it is proven
// for, and a transaction outside that range loads its own.
type collSchema struct {
	name string
	ns   *btree.Namespace
	// indexes, ftsIndexes and vindexes are the range, full-text and vector
	// index sets. The slices are never mutated in place. Index objects are
	// shared between versions: one whose definition, format and root pages a
	// view still has is carried over, with its sketch, buffers and caches.
	indexes    []*index
	ftsIndexes []*ftsIndex
	vindexes   []*vectorIndex

	// validFrom is the schema cookie of the view the version was read from,
	// or the cookie its schema change commits with. A transaction at an
	// older snapshot does not use it.
	validFrom uint32
	// gen is the peer generation (schemaEpoch.gen) the version is proven
	// for: installed or verified by a transaction of that generation.
	gen atomic.Uint64
	// names lists the names the collection went by, oldest first, each with
	// the cookie it took effect at; nil for a collection never renamed
	// through this handle. A transaction older than a rename finds the
	// collection in its snapshot under the name of that time.
	names *[]nameSince
}

type nameSince struct {
	name string
	from uint32
}

// nameAt returns the name the collection has in a snapshot at cookie.
func (s *collSchema) nameAt(cookie uint32) string {
	if s.names == nil {
		return s.name
	}
	names := *s.names
	for i := len(names) - 1; i >= 0; i-- {
		if cookieLE(names[i].from, cookie) {
			return names[i].name
		}
	}
	return names[0].name
}

// renamed returns the names history with the name the collection takes at
// cookie appended.
func (s *collSchema) renamed(name string, cookie uint32) *[]nameSince {
	var names []nameSince
	if s.names != nil {
		names = *s.names
	} else {
		names = []nameSince{{name: s.name}}
	}
	names = append(names[:len(names):len(names)], nameSince{name: name, from: cookie})
	return &names
}

// clone returns a copy to edit and log; gen starts unset.
func (s *collSchema) clone() *collSchema {
	return &collSchema{
		name:       s.name,
		ns:         s.ns,
		indexes:    s.indexes,
		ftsIndexes: s.ftsIndexes,
		vindexes:   s.vindexes,
		validFrom:  s.validFrom,
		names:      s.names,
	}
}

// sameAs reports that two versions bind the same name, data tree and index
// objects.
func (s *collSchema) sameAs(o *collSchema) bool {
	if s.name != o.name || s.ns.RootPage() != o.ns.RootPage() ||
		len(s.indexes) != len(o.indexes) || len(s.ftsIndexes) != len(o.ftsIndexes) || len(s.vindexes) != len(o.vindexes) {
		return false
	}
	for i := range s.indexes {
		if s.indexes[i] != o.indexes[i] {
			return false
		}
	}
	for i := range s.ftsIndexes {
		if s.ftsIndexes[i] != o.ftsIndexes[i] {
			return false
		}
	}
	for i := range s.vindexes {
		if s.vindexes[i] != o.vindexes[i] {
			return false
		}
	}
	return true
}

// cookieLE reports a <= b for schema cookies: they increment per commit and
// are compared modulo 2^32, like the counters in btree.
func cookieLE(a, b uint32) bool {
	return int32(a-b) <= 0
}

// schemaEpoch is what this process knows of the schema cookie's history. It
// is replaced as a whole, so a reader sees the three values of one moment.
//
// known is the newest cookie through which every schema change is reflected
// in the handles: a change of this process replaces the head of the handle it
// went through before known passes its cookie. Another process's change says
// nothing of which collection it touched, so it starts a new generation at
// its cookie, and each handle is verified against the catalog when a
// transaction of that generation first uses it. Within a generation every
// change past start is one of this process, which makes a head stamped with
// the generation valid from max(validFrom, start) through known.
type schemaEpoch struct {
	gen   uint64
	start uint32
	known uint32
}

// observeCookie brings the epoch up to the snapshot a transaction begins at:
// a cookie past known that this process is not committing right now is
// another process's schema change.
//
// The cookie this process announced is its commit becoming visible: the
// heads it changed are installed, the registry settled and known moved
// within instructions of the publication (commonTx.schemaCommitted), and
// the transaction waits for that rather than work beside it — the heads of
// that moment are the pre-commit ones, and so are the names the handles
// answer to; a transaction that took them for the committed state would
// retire the handle being renamed, or register a second one for the
// collection being created. A commit that publishes nothing withdraws its
// announcement once it returns (writeTx.Commit, on every exit), and the
// wait ends with the withdrawal: the cookie is another process's after
// all. The wait yields after a few spins, for a committer that was
// descheduled.
