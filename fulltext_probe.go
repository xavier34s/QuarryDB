package quarrydb

import (
	"errors"
	"math"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// fulltext_probe.go implements the probe (predicate) form of a $text query:
// given ONE document id, decide whether the compiled $text predicate matches it
// and compute its BM25 score — without walking any posting list. Each probe
// costs a docmap point-get, a docinfo point-get, and one postings-chunk
// point-get per query term. The planner uses this to drive a $text query from
// a selective index or a primary-key restriction instead of the posting lists.
//
// PARITY CONTRACT: for any document, the prober must produce EXACTLY the same
// match verdict and BIT-IDENTICAL score as the driver scan (searchCandidates).
// Both sides share ftsExec.compileClauses (clause order, required bits),
// ftsExec.postingTF / positionsOf (the $fields scope) and ftsExec.bm25
// (formula and float evaluation order), and this file adds each doc's
// per-clause contributions in the same order the driver's scans would have:
// plain terms in first-seen order, then groups in clause order. A bounded
// write verb selects rows by (score desc, IntDocID asc), so an epsilon here is
// wrong rows, not noise — the differential test in fulltext_probe_test.go
// pins this.
//
// A prefix clause has no probe form: its merged-completion IDF is the number
// of documents holding any completion, known only after the completions'
// postings are walked in full. detectFtsQuery leaves such a predicate with no
// Probe, so the driver is the only plan; newFtsProber refuses it as a guard.

// probeTerm is one plain term with its precomputed IDF.
type probeTerm struct {
	term   string
	idf    float64
	df     uint64
	reqBit uint64
}

// probeGroup is one compiled phrase or anchored clause, resolved for probing.
type probeGroup struct {
	anchored bool
	dead     bool        // some constituent has df == 0 → can't match
	terms    []probeTerm // constituents (idf unused)
	idfSum   float64     // summed constituent IDF
	reqBit   uint64
}

// errFtsPrefixProbe reports a prefix clause reaching the prober, which
// detectFtsQuery's nil Probe must prevent.
var errFtsPrefixProbe = errors.New("quarrydb: internal: prefix clause has no probe form")

// ftsProber evaluates the compiled $text predicate against single documents.
// Not safe for concurrent use; one per query execution.
type ftsProber struct {
	e  ftsExec
	fx *ftsIndex
	tx *btree.ReadTx

	plain       []probeTerm
	groups      []probeGroup
	negs        []probeGroup
	requiredAll uint64

	keyBuf    []byte
	valBuf    []byte
	fwdBuf    []byte
	mapValBuf []byte
	posBufs   [][]uint32
	posBufB   [][]uint32

	// hasPositive is false when no positive clause can match anything (all
	// df == 0 or the query analyzed to nothing): every probe is then a miss,
	// matching the driver's empty candidate stream.
	hasPositive bool

	// per-Probe scoring state (fields, not closures: Probe runs once per
	// candidate in the planner's inner loop and must not allocate).
	curMatched  bool
	curDlLoaded bool
	curScore    float64
	curMask     uint64
	curDl       float64
}

// curDocLen returns the probed document's token length, loading it once.
func (p *ftsProber) curDocLen(intId uint64) (float64, error) {
	if !p.curDlLoaded {
		dl, err := p.e.docLen(intId)
		if err != nil {
			return 0, err
		}
		p.curDl = float64(dl)
		p.curDlLoaded = true
	}
	return p.curDl, nil
}

// addContribution mirrors the driver's addScore for the probed document.
func (p *ftsProber) addContribution(intId uint64, idf, tf float64, reqBit uint64) error {
	d, err := p.curDocLen(intId)
	if err != nil {
		return err
	}
	p.curScore += p.e.bm25(idf, tf, d)
	p.curMask |= reqBit
	p.curMatched = true
	return nil
}

// newFtsProber compiles the $text predicate for probing on the given snapshot.
// Corpus stats (N, avgdl) and term frequencies are resolved against tx, so a
// prober and a driver scan on the same snapshot see identical vocabularies.
func (fx *ftsIndex) newFtsProber(tx *btree.ReadTx, text query.Text) (*ftsProber, error) {
	clauses := text.ParsedClauses()
	p := &ftsProber{fx: fx, tx: tx}

	n, err := ftsGetUint(tx, fx.nsMeta, ftsMetaCount)
	if err != nil {
		return nil, err
	}
	totalTokens, err := ftsGetUint(tx, fx.nsMeta, ftsMetaTokens)
	if err != nil {
		return nil, err
	}
	avgdl := float64(totalTokens) / float64(n)
	if avgdl == 0 || math.IsNaN(avgdl) {
		avgdl = 1
	}
	k1, b := ftsResolveBM25(fx.info.Fulltext)
	weights, weighted := ftsResolveWeights(fx.info.Fulltext, fx.info.Fields)
	scope, scoped, err := fx.resolveScope(text.Fields)
	if err != nil {
		return nil, err
	}
	p.e = ftsExec{
		tx: tx, fx: fx, n: float64(n), avgdl: avgdl, az: fts.NewAnalyzer(),
		k1: k1, b: b, nFields: fx.nFields, weights: weights, weighted: weighted,
		scope: scope, scoped: scoped,
	}
	if n == 0 || len(clauses) == 0 {
		return p, nil // hasPositive stays false: probes never match
	}
