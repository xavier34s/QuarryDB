package quarrydb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sync"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// fulltext_search.go implements the read/query side: BM25 ranking over the
// postings (read path) and the iterator that drives a $text query. See
// docs/fts/DESIGN.md.

// BM25 parameters (Robertson/Sparck-Jones defaults).
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// ErrNoFulltextIndex is returned when a $text query runs against a collection
// that has no full-text index.
var ErrNoFulltextIndex = errors.New("quarrydb: collection has no full-text index for $text")

// ErrMultipleFulltextIndexes is returned when a collection would end up with
// more than one full-text index. A $text clause names no index, so a second one
// makes every $text query on the collection ambiguous: which index is searched
// — and therefore which documents match — would depend on index load order,
// which is creation order in the session that created them and catalog (name)
// order after a reopen. Index several fields from ONE full-text index instead,
// with per-field Weights.
var ErrMultipleFulltextIndexes = errors.New("quarrydb: collection already has a fulltext index; index multiple fields from one")

// ErrFulltextUnknownField is returned when a $text $fields scope names a field
// the collection's full-text index does not cover.
var ErrFulltextUnknownField = errors.New("quarrydb: $text $fields names a field the full-text index does not cover")

// ErrFtsFormatOutdated is returned when a full-text index's postings were written
// by an older build (a different on-disk format version). The fix is to drop and
// recreate the index. quarrydb makes no on-disk back-compatibility promise for
// full-text indexes yet (see docs/fts/DESIGN.md); the postings version byte makes
// this safe (the old blob is rejected, never mis-decoded as corruption).
var ErrFtsFormatOutdated = errors.New("quarrydb: full-text index uses an older on-disk format; drop and recreate the index")

// ftsFormatVersion is the current fts postings format, stamped into fts:meta. It
// tracks fts.PostingsVersion (v2 added per-field TF).
const ftsFormatVersion = uint64(2)

// ftsMapFormatErr converts the low-level unknown-version error from decoding an
// old chunk into the actionable ErrFtsFormatOutdated; other errors pass through.
func ftsMapFormatErr(err error) error {
	if errors.Is(err, fts.ErrUnknownVersion) {
		return ErrFtsFormatOutdated
	}
	return err
}

// searchCandidates runs a bag-of-words BM25 query over the index and returns a
// stream of matched documents ordered by descending score (ties broken by
// ascending IntDocID for determinism) — the source the FtsIter pulls from.
//
// The accumulation phase visits every matching posting (alloc-free: pooled
// flat accumulator + pooled rank scratch), but per-candidate materialization
// (reverse-map lookup + docId copy) happens lazily in the stream, so a
// Limit-cut query allocates O(consumed), not O(matched). The stream's Close
// returns the pooled state; a nil stream means no matches.
//
// Semantics: the $text predicate is parsed into clauses — should clauses from
// $search ("quoted phrases", prefix* terms, "phrase"* prefixes, ^anchored
// clauses, plain terms; OR by default, AND when $defaultOperator:"and"),
// required clauses from $require, and excluded clauses from $exclude. (Boolean
// role comes from the typed sub-field, not inline +/- in the string — see
// query.ParseTextSearch.) Each clause's text is analyzed with the same pipeline
// as indexing. Positive clauses contribute BM25 to a per-document accumulator;
// required clauses also set a bit in the doc's requiredMask (a doc must satisfy
// every required clause to survive); excluded clauses tombstone matching docs.
// A bare word that analyzes to several tokens (notably any CJK run, e.g.
// "東京都" → "東京","京都") becomes an implicit phrase matched by positional
// adjacency — this is what makes CJK substring search correct. $fields scopes
// every clause to the listed index fields (postings outside the scope are
// invisible). A pure bag-of-words OR query reduces exactly to the v1 behavior
// (same term scan order, same float64 summation), so BM25 ranking is unchanged.
func (fx *ftsIndex) searchCandidates(tx *btree.ReadTx, text query.Text) (qplanner.FtsCandidateStream, error) {
	clauses := text.ParsedClauses()
	if len(clauses) == 0 {
		return nil, nil
	}
	scope, scoped, err := fx.resolveScope(text.Fields)
	if err != nil {
		return nil, err
	}

	n, err := ftsGetUint(tx, fx.nsMeta, ftsMetaCount)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		return nil, nil
	}
	totalTokens, err := ftsGetUint(tx, fx.nsMeta, ftsMetaTokens)
	if err != nil {
		return nil, err
	}
	avgdl := float64(totalTokens) / float64(n)
	if avgdl == 0 {
		avgdl = 1
	}

	// Per-query score accumulator: a flat open-addressing IntDocID->score table
	// with O(1) generation reset, pooled across queries (see ftsScoreAcc). It
	// replaces a per-query map[uint64]float64 that would grow/rehash as a common
	// term accumulates thousands of docs. On success its ownership transfers to
	// the returned stream (released in Close); every error path puts it back.
	acc := ftsScoreAccPool.Get().(*ftsScoreAcc)
	acc.reset()

	k1, b := ftsResolveBM25(fx.info.Fulltext)
	weights, weighted := ftsResolveWeights(fx.info.Fulltext, fx.info.Fields)
	e := ftsExec{
		tx: tx, fx: fx, acc: acc, n: float64(n), avgdl: avgdl, az: fts.NewAnalyzer(),
		k1: k1, b: b, nFields: fx.nFields, weights: weights, weighted: weighted,
		scope: scope, scoped: scoped,
	}
	if err = e.run(clauses, text.DefaultAnd); err != nil {
		ftsPutAcc(acc)
		return nil, ftsMapFormatErr(err)
	}

	// Rank in the accumulator's pooled scratch: sort by score desc / docID asc.
	// appendTo applies the required-mask gate and drops tombstoned docs.
	acc.scratch = acc.appendTo(acc.scratch[:0], e.requiredAll)
	if len(acc.scratch) == 0 {
		ftsPutAcc(acc)
		return nil, nil
	}
	slices.SortFunc(acc.scratch, func(a, b scoredDoc) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		if a.docID < b.docID {
			return -1
		}
		if a.docID > b.docID {
			return 1
		}
		return 0
	})

	return &ftsCandidateStream{tx: tx, fx: fx, acc: acc}, nil
}

// ftsExec carries the per-query scoring state shared across clauses.
type ftsExec struct {
	tx          *btree.ReadTx
	fx          *ftsIndex
	acc         *ftsScoreAcc
	n           float64 // corpus doc count
	avgdl       float64
	az          *fts.Analyzer
	k1, b       float64           // BM25 params for this index (resolved from FulltextParams)
	nFields     int               // number of indexed fields
	weights     []float64         // per-field BM25F boost (len nFields); nil when unweighted
	weighted    bool              // any field weight != 1.0 — enables the per-field score path
	scope       uint64            // FieldMask of the $fields scope (every field when unscoped)
	scoped      bool              // scope leaves out at least one indexed field
	dlBuf       []byte            // reusable docinfo value buffer (one per query)
	tokBuf      []fts.Token       // reusable analyze() output
	prefixBuf   []byte            // reusable postings key-prefix (one per query)
	chunkIt     fts.ChunkIterator // reused across every chunk/term of the query (Reset)
	posBuf      []uint32          // scratch: a posting's full position list (scoped decode)
	tfBuf       []uint32          // scratch: a posting's sparse per-field TFs (scoped decode)
	posOut      []uint32          // scratch: a posting's in-scope positions (prefix walks)
	maxDocID    uint64            // fts:meta seq, read on first use (docBits sizing)
	requiredAll uint64            // OR of every allocated required-clause bit
	nextBit     uint              // next required-clause bit index
}

// resolveScope maps a $text $fields list to the FieldMask of the index's
// fields. An empty list is every field (scoped == false).
func (fx *ftsIndex) resolveScope(fields []string) (mask uint64, scoped bool, err error) {
	all := ^uint64(0)
	if fx.nFields < 64 {
		all = uint64(1)<<uint(fx.nFields) - 1
	}
	if len(fields) == 0 {
		return all, false, nil
	}
	for _, name := range fields {
		i := slices.Index(fx.info.Fields, name)
		if i < 0 {
			return 0, false, fmt.Errorf("%w: %q", ErrFulltextUnknownField, name)
		}
		mask |= uint64(1) << uint(i)
	}
	return mask, mask != all, nil
}

// idf is the BM25 inverse document frequency of a term (or merged term) seen in
// df documents. Every scorer and the prober go through it, so a term's weight
// is the same float wherever it is computed.
func (e *ftsExec) idf(df uint64) float64 {
	return math.Log(1 + (e.n-float64(df)+0.5)/(float64(df)+0.5))
}

// postingTF returns the scored term frequency of the iterator's current posting
// — under BM25F the pseudo-frequency Σ weight_f · tf_f over the in-scope fields,
// otherwise the plain in-scope total — and whether the posting is visible at
// all. A posting whose fields all lie outside the $fields scope is invisible:
// it neither matches nor scores nor sets a required bit.
func (e *ftsExec) postingTF(it fts.ChunkIterator) (tf float64, ok bool) {
	mask := it.FieldMask()
	if e.scoped {
		mask &= e.scope
		if mask == 0 {
			return 0, false
		}
	}
	if !e.weighted {
		if !e.scoped {
			return float64(it.TF()), true
		}
		var sum uint32
		for m := mask; m != 0; m &= m - 1 {
			sum += it.FieldTF(bits.TrailingZeros64(m))
		}
		return float64(sum), true
	}
	// Ascending field order, one product per occupied field: the same terms in
	// the same order as the unscoped v2 loop, so unscoped scores are unchanged.
