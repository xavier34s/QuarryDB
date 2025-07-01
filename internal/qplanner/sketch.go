package qplanner

import (
	"encoding/binary"
	"slices"
	"sync/atomic"

	"github.com/cespare/xxhash/v2"
)

// IndexSketch is a multi-level frequency sketch for cardinality estimation.
//
// A compound index (a, b, c) keeps one isolated count-row per prefix length:
// level 0 counts values of `a`, level 1 counts `(a, b)`, level 2 counts the full
// `(a, b, c)`. Each level owns its own Size-bucket window of the flat Buckets
// array (level L → Buckets[L*Size : (L+1)*Size]); a value hashes only within its
// level, so a high-cardinality deep level cannot pollute the shallow levels the
// CBO relies on for prefix-scan selectivity. A single-field index has Levels==1
// and behaves exactly like the original single-row sketch.
//
// Two distinct totals are tracked and must not be conflated:
//   - docCount   — the collection document count, incremented ONCE per indexed
//     document regardless of how many entries it produces. This is the
//     query.docCount() proxy and is independent of sparsity / multikey fan-out.
//   - levelTotals[L] — the number of live index ENTRIES at level L. Sparse
//     documents contribute none; an array-valued field contributes one per
//     distinct element. So levelTotals[L] != docCount in general, and differs
//     between levels. Exposed via EntryCount(L).
//
// All methods are safe for concurrent use via atomic operations, except
// Snapshot: the writer's.
//
// # Plan-time only
//
// A sketch read may decide a PLAN — which index to pick, what cost to assign,
// what size to preallocate. It may NOT decide an ANSWER: no caller may treat a
// zero Estimate as "no rows match" and skip the scan, or return GetDocCount as
// a query result.
//
// The sketch is not snapshot-isolated, so it can disagree with the caller's
// snapshot in either direction. A write tx mutates the live sketch before it
// commits; a savepoint's rollback restores the sketches the savepoint wrote
// (Snapshot, Restore), and the deltas of a tx that rolled back or whose
// commit failed survive until the next write tx begins
// (db.resetUncommittedSketches). A peer process's commits arrive only via the
// advisory reload in db.checkStale, which is fail-soft: a decode error keeps
// the stale copy. A plan-time read tolerates all of this — a wrong cost means a
// slower query, and execution still runs against the snapshot. An answer-time
// read does not: a wrong estimate of zero is a wrong answer.
//
// Making an answer-time read safe requires storing sketches in the btree under
// a versioned key and consulting them through the snapshot. Freshness checks or
// retries at the call site do not substitute — they only narrow the race.
type IndexSketch struct {
	// Buckets holds Levels*Size counts; level L occupies [L*Size:(L+1)*Size].
	Buckets []uint64
	// Size is the number of buckets per level.
	Size int
	// Levels is the number of prefix levels (>=1), equal to the number of
	// fields in the index.
	Levels int

	// levelTotals[L] is the live entry count at level L (see type doc).
	levelTotals []uint64
	// docCount is the collection document count (see type doc).
	docCount atomic.Uint64
	// needsRebuild is set when a legacy single-level blob was loaded into a
	// multi-level sketch: the deep (full-key) level is populated but the shallow
	// levels are empty and must be re-accrued by a background rescan. Not
	// serialized.
	needsRebuild atomic.Bool
}

// sketchMagic tags the V2 multi-level on-disk format. Legacy V1 blobs (a single
// flat bucket row, optionally followed by an 8-byte docCount) carry no magic and
// are detected by its absence, then loaded into the full-key level.
var sketchMagic = [4]byte{'S', 'K', '0', '2'}

// sketchHeaderLen is the V2 header size: magic(4) + levels(4) + size(4).
const sketchHeaderLen = 12

// NewIndexSketch creates a sketch with the given per-level bucket count and
// number of prefix levels. A non-positive size falls back to DefaultSketchSize;
// levels below 1 are clamped to 1.
func NewIndexSketch(size, levels int) *IndexSketch {
	if size <= 0 {
		size = DefaultSketchSize
	}
	if levels < 1 {
		levels = 1
	}
	return &IndexSketch{
		Buckets:     make([]uint64, size*levels),
		Size:        size,
		Levels:      levels,
		levelTotals: make([]uint64, levels),
	}
}

// NumLevels returns the number of prefix levels.
func (s *IndexSketch) NumLevels() int { return s.Levels }

// NeedsRebuild reports whether shallow levels were left empty by a legacy load
// and should be re-accrued by a full rescan.
func (s *IndexSketch) NeedsRebuild() bool { return s.needsRebuild.Load() }

// MarkRebuilt clears the rebuild flag after a rescan has repopulated the
// shallow levels.
func (s *IndexSketch) MarkRebuilt() { s.needsRebuild.Store(false) }

func (s *IndexSketch) validLevel(level int) bool {
	return level >= 0 && level < s.Levels
}

// bucket returns the absolute bucket index for the given encoded prefix value at
// the given level.
func (s *IndexSketch) bucket(level int, value []byte) uint64 {
	return uint64(level*s.Size) + xxhash.Sum64(value)%uint64(s.Size)
}

// Increment increments the count for the given encoded prefix value at the given
