package btree

import (
	"sync"
	"sync/atomic"
)

// snapCountersMemo remembers the page-1 counters (FileChangeCount and
// SchemaCookie) of one snapshot, so that a read transaction pinning the same
// snapshot learns them without reading page 1. A commit of this process
// stores the snapshot it produces as it becomes visible; a read begin that
// had to read the counters stores what it read.
//
// The key is what identifies a snapshot to this process (see DB.beginRead):
// the WAL-index header, which is unique per commit when it comes from the
// shared memory — change counter, frame checksum and salts — and for the
// header synthesized in-process, which is a frame number only, the
// dataVersion with it.
//
// Readers take no lock: every field is an atomic, framed by a sequence
// number that is odd while a writer is inside and changes with every write.
