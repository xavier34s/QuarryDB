package qplanner

import (
	"fmt"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// fts_probe_iter.go holds the probe form of a $text query: instead of the
// posting lists driving the query (FtsIter), another access path — a
// primary-key restriction or a secondary index — enumerates candidate docIds
// and each candidate is verified against the text index individually. The
// per-candidate cost is a few point-gets instead of a page fetch, and the
// posting lists are never walked. Plan selection between the two forms is the
// CBO's cost comparison in buildTextPlan.

// FtsProber verifies the $text predicate for single documents. Implemented by
// the quarrydb layer (it owns the fts namespaces); the contract mirrors
// FtsSearchFunc. Probe must return the same verdict and a bit-identical score
// to what the driver scan would produce for the same document on the same
// snapshot — intId is the document's stable IntDocID, the driver's tie-break
// key for equal scores.
type FtsProber interface {
	Probe(docId []byte) (score float64, intId uint64, ok bool, err error)
	Close()
}

// FtsProbeFunc opens a prober on the given read tx. A nil FtsProbeFunc on the
// spec means the probe form is unavailable and only the driver plan is legal.
type FtsProbeFunc func(tx *btree.ReadTx) (FtsProber, error)

// FtsStatsFunc computes the predicate's plan-time stats on the plan's read tx.
type FtsStatsFunc func(tx *btree.ReadTx) (FtsPlanStats, error)

// FtsPlanStats are the plan-time cost inputs of the $text predicate, filled by
// the quarrydb layer from the index's exact per-term document frequencies.
type FtsPlanStats struct {
	// SumDF is the posting count the driver scan must accumulate.
	SumDF float64
	// ProbeTerms is the number of postings-chunk point-gets one probe costs.
	ProbeTerms float64
	// EstMatches estimates how many documents match the predicate.
	EstMatches float64
	// CorpusDocs is the fts corpus document count (meta N) — the TotalDocs
	// fallback when no secondary-index sketch published one.
	CorpusDocs float64
	// Valid gates cost-based probe selection; false (unit tests, stats read
	// failure) keeps the driver-only behavior.
	Valid bool
}

// FtsProbeIter filters an upstream candidate stream through the $text
// predicate.
//
// Two modes:
//   - streaming (Rank == false): each upstream row is probed as it is pulled;
//     misses are dropped, hits pass through unchanged (key and multiKey
//     preserved, so downstream dedup stages keep working). Upstream order is
//     preserved — used when a real-field sort (or no ordering need) makes the
//     relevance order irrelevant.
//   - rank (Rank == true): the upstream is drained (deduped by docId), every
//     distinct candidate probed, and the matches re-emitted in the driver's
//     exact order — (score desc, IntDocID asc) — so a relevance-ordered probe
//     plan is row- and order-identical to the FtsIter plan.
//
// Matched scores are recorded in Plan.Scores keyed by docId; the sidecar is
// created unconditionally for probe plans because the downstream
// ScoreInjectIter reads it to decorate fetched documents with _score.
type FtsProbeIter struct {
	Spec   *FtsQuerySpec
	Source Iterator
	Tx     *btree.ReadTx
	Plan   *Plan
	// TopK, when > 0, bounds the rank-mode materialization to the best K
	// matches under the driver order (K = Limit + Offset, like SortIter's
	// bounded heap); 0 keeps every match (no limit, or offset-only).
	TopK int
	Rank bool

	inited bool
	prober FtsProber

	// rank state: docId bytes live in arena, entries reference spans.
	entries   []probeEntry
	arena     []byte
	keptBytes int
	idx       int
}

// rankBetter is the driver's candidate order: score desc, IntDocID asc.
func rankBetter(aScore float64, aInt uint64, bScore float64, bInt uint64) bool {
	if aScore != bScore {
		return aScore > bScore
	}
	return aInt < bInt
}
