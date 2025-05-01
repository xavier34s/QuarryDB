package qplanner

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// fieldSelEntry holds per-field selectivity from single-field index sketches.
type fieldSelEntry struct {
	field string
	sel   float64
}

// CandidatePlan represents one plan alternative considered by the CBO.
type CandidatePlan struct {
	Name    string        // "FullScan", "IndexSeek(a)", "IndexScan(a)"
	Cost    float64       // computed cost
	EstRows float64       // estimated rows scanned/fetched
	details func() string // lazy one-line cost formula (only evaluated by ExplainString)
}

// Details returns the cost formula string, computing it lazily on first call.
func (c *CandidatePlan) Details() string {
	if c.details != nil {
		return c.details()
	}
	return ""
}

// ExplainInfo holds rich explain metadata collected during BuildPlan.
type ExplainInfo struct {
	TotalDocs   int
	Selectivity float64
	Candidates  []CandidatePlan // all plans considered, sorted by cost
	ChosenIndex string
}

// Plan holds the root iterator of a query execution plan.
type Plan struct {
	Root      Iterator
	DocParsed *anyenc.Value // set by FilterIter/FetchIter/FullScanIter after parsing

	// DocRaw is the current row's decoded (s2-decompressed) document bytes,
	// set by a RawForSort FullScanIter instead of parsing. Consumed — and
	// cleared — by SortIter's raw sort-key path. Valid only until the next
	// row's decode: the bytes live in the parser's decode buffer.
	DocRaw []byte

	// Distances is the per-document ANN distance sidecar for a vector query
	// (docId bytes -> distance). Populated by VectorIter; consumed by the
	// public iterator's Distance(). nil for non-vector plans.
	Distances *FloatSidecar

	// Scores is the per-document BM25 relevance sidecar for a full-text query
	// (docId bytes -> score). Populated by FtsIter; consumed by the public
	// iterator's Score(). nil for non-fts plans.
	Scores *FloatSidecar

	// CBO metadata (for Explain)
	Name      string  // "FullScan", "IndexSeek", "IndexScan"
	Cost      float64 // computed cost
	IndexName string  // name of the index used (empty for full scan)
	Ordered   bool    // the index's ordered-channel candidate was chosen (CBOIndex.Ordered)

	Explain ExplainInfo // rich explain data
}

// Close releases all cursor resources held by the plan's iterator chain.
func (p *Plan) Close() {
	if p.Root != nil {
		p.Root.Close()
	}
}

// String returns a human-readable description of the full plan chain.
func (p *Plan) String() string {
	if p.Root == nil {
		return "NoPlan"
	}
	return p.Root.String()
}

// ExplainString returns a multi-line human-readable explain output with
// cost breakdown and all candidate plans considered.
func (p *Plan) ExplainString() string {
	var sb strings.Builder

	// Header line
	sb.WriteString(fmt.Sprintf("Plan: %s", p.Name))
	if p.IndexName != "" {
		sb.WriteString(fmt.Sprintf("  Index: %s", p.IndexName))
	}
	sb.WriteString(fmt.Sprintf("  Cost: %.1f\n", p.Cost))

	// Selectivity info
	info := &p.Explain
	estRows := float64(info.TotalDocs) * info.Selectivity
	sb.WriteString(fmt.Sprintf("  Selectivity: %.2f (%.0f of %d docs)\n", info.Selectivity, estRows, info.TotalDocs))

	// Iterator chain
	sb.WriteString(fmt.Sprintf("  Iterator: %s\n", p.String()))

	// Chosen candidate's cost details
	chosenName := p.chosenCandidateName()
	for i := range info.Candidates {
		c := &info.Candidates[i]
		if c.Cost == p.Cost && p.isChosen(c.Name, chosenName) {
			if d := c.Details(); d != "" {
				sb.WriteString(fmt.Sprintf("  Cost breakdown: %s\n", d))
			}
			break
		}
	}

	// Candidates list
	if len(info.Candidates) > 0 {
		sb.WriteString("Candidates:\n")
		for i, c := range info.Candidates {
			chosen := ""
			if c.Cost == p.Cost && p.isChosen(c.Name, chosenName) {
				chosen = "  [chosen]"
			}
			sb.WriteString(fmt.Sprintf("  %d. %-25s cost=%-10.1f est_rows=%.0f%s\n",
				i+1, c.Name, c.Cost, c.EstRows, chosen))
		}
	}

	return sb.String()
}

// formatFullScanDetails returns a cost formula string for a full scan plan.
func formatFullScanDetails(totalDocs, estimatedYield float64, needSort, idBoundsSeek bool, topK float64) string {
	perDocCost := CostDocFetch
	label := "fetch"
	if totalDocs > 500 && !idBoundsSeek {
		perDocCost = CostScanDoc
		label = "scan"
	}
	s := fmt.Sprintf("%.0f×%s(%g) + %.0f×filter(%g)", totalDocs, label, perDocCost, totalDocs, CostFilter)
	if needSort {
		s += fmt.Sprintf(" + sort(%.0f)=%.1f + %.0f×materialize(%g)",
			estimatedYield, boundedSortCost(estimatedYield, topK), sortKept(estimatedYield, topK), CostMaterialize)
	}
	s += fmt.Sprintf(" = %.1f", computeFullScanCost(totalDocs, estimatedYield, needSort, idBoundsSeek, topK))
	return s
}

// formatSeekDetails returns a cost formula string for an index seek plan.
// walkRows is the entry walk of a whole-index presence scan, 0 for a seek.
func formatSeekDetails(nSeeks, estRows, fetchCost, seekSortCost, walkRows float64) string {
	s := fmt.Sprintf("%.0f×seek(%g) + %.0f×fetch(%g) + %.0f×filter(%g)",
		nSeeks, CostIndexSeek, estRows, fetchCost, estRows, CostFilter)
	if walkRows > 0 {
		s += fmt.Sprintf(" + %.0f×walk(%g)", walkRows, CostSeqRead)
	}
	if seekSortCost > 0 {
		s += fmt.Sprintf(" + sort=%.1f", seekSortCost)
	}
	total := (nSeeks * CostIndexSeek) + (estRows * fetchCost) + (estRows * CostFilter) + (walkRows * CostSeqRead) + seekSortCost
	s += fmt.Sprintf(" = %.1f", total)
	return s
}

// formatScanDetails returns a cost formula string for an index scan plan.
func formatScanDetails(scanRows, fetchCost float64, hasLimit bool) string {
	s := fmt.Sprintf("%.0f×seek(%g) + %.0f×fetch(%g) + %.0f×filter(%g)",
		scanRows, CostIndexSeek, scanRows, fetchCost, scanRows, CostFilter)
	if hasLimit {
		s += " [limit-optimized]"
	}
	total := (scanRows * CostIndexSeek) + (scanRows * fetchCost) + (scanRows * CostFilter)
	s += fmt.Sprintf(" = %.1f", total)
	return s
}

// PlanParams holds all the parameters needed to build a query plan.
type PlanParams struct {
	Tx       *btree.ReadTx
	DataNs   *btree.Namespace
	Filter   query.Filter
	Sorter   query.Sort
	IDBounds query.Bounds

	// SortFields is Sorter.Fields(), when the caller resolved it already; the
	// planner reads it through sortFields, which resolves it once otherwise.
	SortFields []query.SortField

	// PrimaryKey is the collection's primary-key field. Empty ⇒ "id". A single
	// Sort on this field needs no SortIter because a full scan already yields
	// primary-key order.
	PrimaryKey string

	Limit  int
	Offset int
	Buf    *syncpool.DocBuffer

	// CBO parameters
	TotalDocs  int
	Indexes    []CBOIndex
	IndexHints []IndexHintParam

	// CountOnly signals that the caller only needs a count of matching documents.
	// When true and the chosen index covers all filter fields, FetchIter and
	// FilterIter are skipped (covering index count optimization).
	CountOnly bool

	// NoExplain says the caller never reads Plan.Explain (Iter and the
	// write verbs): the candidate report — names, cost formulas and their
	// closures — is not built. The plan choice never reads it.
	NoExplain bool

	// FieldBounds is an optional pre-computed bounds result.
	// When set, calculateSelectivity uses cached bounds instead of calling
	// filter.IndexBounds repeatedly (avoids ~N redundant filter tree traversals).
	FieldBounds *BoundsResult

	// Vector, when set, makes this a vector (ANN) query: BuildPlan builds a
	// VectorIter source and ignores all other indexes. Filter (the residual,
	// minus the vector clause) and Sorter still apply as downstream stages.
	Vector *VectorQuerySpec

	// Fts, when set, makes this a full-text query: BuildPlan builds an FtsIter
	// source and ignores all other indexes. Filter (the residual, minus the
	// $text clause) and Sorter still apply as downstream stages.
	Fts *FtsQuerySpec
}

// sortFields returns Sorter's field list, resolved once per plan.
func (p *PlanParams) sortFields() []query.SortField {
	if p.SortFields == nil && p.Sorter != nil {
		p.SortFields = p.Sorter.Fields()
	}
	return p.SortFields
}

// IndexHintParam mirrors the public IndexHint type.
type IndexHintParam struct {
	IndexName string
	Boost     int
}

// CBOIndex represents an index candidate for the CBO planner.
type CBOIndex struct {
	Info    *IndexInfo
	Sketch  *IndexSketch
	Bounds  query.Bounds
	Reverse []bool // per-field reverse flags

	// Ns is the index's B-tree namespace, used by BuildPlan to estimate range
	// selectivity via page interpolation (RangeFraction) at plan time. May be nil
	// in unit tests, in which case the planner falls back to DefaultRangeSelectivity.
	Ns *btree.Namespace

	// BoundFields is the number of index fields covered by the bound chain.
	// Sketch estimates are only valid when BoundFields == len(Info.FieldNames).
	BoundFields int

	// UsableFields is how many leading index fields the bound chain and the
	// entry-level cover filters may use — len(Info.FieldNames), or
	// Info.SharedFrom when the index may hold correlated fan-out entries
	// (0 in hand-built candidates means no cap).
	UsableFields int

	// PointLookup is true when ALL original bounds are equality (Start == End),
	// before AdjustBoundsForNonUnique modifies End. This allows correct sketch estimation.
	PointLookup bool

	// ScalarProven is true when the index provably holds no fan-out (multikey)
	// entries in the query's snapshot — the sticky index-level multikey flag
	// read through the query's own read tx (index.go isScalarProven). False
	// means "unknown or multikey": the flag is only resolved when a consumer
	// needs it (a systemNS point Get per index), so absence of proof must
	// always degrade to the conservative path.
	ScalarProven bool

	// Sort coverage analysis
	ExactSort   bool
	PartialSort bool

	// Ordered marks the second candidate of an index built from the ordered
	// channel (BoundsResult.LookupOrdered: the conjunct that keeps the index
	// order-providing); Explain names it kind(index)[ordered]. In the bool
	// run, so the struct does not grow.
	Ordered bool

	// sparseComplete memoizes sparseIndexComplete for this candidate, valid
	// only for the filter of the plan the candidate was built for —
	// candidates are built per plan and never reused across filters. Kept in
	// the bool run so the struct does not grow. Planner-internal.
	sparseComplete      bool
	sparseCompleteKnown bool

	// SortMatchStart is the index-field position where IndexSortMatch aligned
	// the sort run (0 for a prefix match, or the equality prefix when the
	// equality-pinned start wins). shouldReverse reads idx.Reverse[SortMatchStart]
	// to decide forward vs reverse scan. Only load-bearing when ExactSort is true.
	SortMatchStart int

	// rangeSel is the within-index selectivity of this index's RANGE bounds,
	// estimated by BuildPlan via B-tree page interpolation (sum of RangeFraction
	// over the bounds). It is the real ordered-stats estimate the hash sketch
	// cannot give for ranges. Zero means "not computed" (no read txn / namespace,
	// or an equality lookup that uses the sketch instead) — the estimators then
	// fall back to DefaultRangeSelectivity. Planner-internal; not set by callers.
	rangeSel float64

	// EstBounds is the tuple bounds to RATE — the tight channel
	// (ComputeIndexBoundsTight) when it differs from Bounds, or the
	// bracket-exact bounds a sort-edge widening opened up in Bounds.
	// DOC-SELECTIVITY ESTIMATION ONLY:
	// rangeSelTight ranks them so a two-sided range's match fraction is rated
	// (lo,hi) instead of (lo,+inf). Seeks — and the SCAN-COST estimate, which
	// must price the entries the chain actually visits — keep Bounds unless
	// the index is proven fan-out-free (then Bounds IS tight and EstBounds is
	// nil). An index whose entries outnumber the documents gets no tight
	// EstBounds either (query.go buildCBOIndexesInto, FanOut): a document can
	// satisfy each conjunct through a different element, so the intersection
	// describes no document set and only the wide bounds bound the matches
	// from above. Built through the same reverse-flag transform as Bounds, so
	// RangeFraction ranks them in stored-key space.
	EstBounds query.Bounds

	// rangeSelTight is the interpolated fraction of EstBounds (== rangeSel
	// when EstBounds is nil). It feeds calculateSelectivity's per-field match
	// fraction (how many DOCS match — tight is sound and more accurate there)
	// but never the seek/scan cost terms, which are priced from the bounds
	// the chain executes with (rangeSel over Bounds): costing tight while
	// seeking wide undercharges the seek and picks index scans that still
	// walk half the index. Planner-internal.
	rangeSelTight float64
}

// candidateName is the Explain name of this candidate: kind(index) for the
// primary, kind(index)[ordered] for the index's ordered-channel candidate.
func (idx *CBOIndex) candidateName(kind string) string {
	return candidateName(kind, idx.Info.Name, idx.Ordered)
}

func candidateName(kind, index string, ordered bool) string {
	if ordered {
		return kind + "(" + index + ")[ordered]"
	}
	return kind + "(" + index + ")"
}

// chosenCandidateName is the Explain name of the candidate this plan runs:
// exact for the three CBO kinds (an index's two candidates share a prefix),
// empty for the driver plans that name their candidates on their own.
func (p *Plan) chosenCandidateName() string {
	switch p.Name {
	case "FullScan":
		return p.Name
	case "IndexSeek", "IndexScan":
		return candidateName(p.Name, p.IndexName, p.Ordered)
	}
	return ""
}

// isChosen reports whether a candidate name is the plan's: by exact name
// when chosenCandidateName knows it, by prefix otherwise.
func (p *Plan) isChosen(name, chosenName string) bool {
	if chosenName != "" {
		return name == chosenName
	}
	return strings.Contains(name, p.Name)
}

// fullKeyPointBound reports whether the bound chain pins EVERY index field
// with an equality. One definition for its three consumers — the CoverIter
// routing gate and the two IndexIter.FullKeyBound assignments — so they can
// never drift on what "full-key point bound" means (a doc contributes at most
// one entry per full key tuple, even on a multikey index; a trailing RANGE
// bound does not qualify).
func (idx *CBOIndex) fullKeyPointBound() bool {
	return idx.PointLookup && idx.BoundFields == len(idx.Info.FieldNames)
}

// BuildPlan constructs an iterator chain using the Cost-Based Optimizer.
// It evaluates full scan, index seek, and index scan plans, then picks the cheapest.
func BuildPlan(params *PlanParams) *Plan {
	// Every path prices range candidates from a measurement, not a guess —
	// the $text and $knn probe/driver decisions included.
	measureRanges(params)

	// Vector query: the $knn clause is enforced by the ANN driver (VectorIter)
	// or the exact pre-filter probe (VectorScoreIter); buildKnnPlan costs both
	// against the query's other access paths and picks the cheapest.
	if params.Vector != nil {
		return buildKnnPlan(params)
	}
	// Full-text query: the $text predicate is enforced by the driver (FtsIter)
	// or the probe (FtsProbeIter) form; buildTextPlan costs both against the
	// query's other access paths and picks the cheapest.
	if params.Fts != nil {
		return buildTextPlan(params)
	}

	needSort := params.Sorter != nil
	needFilter := params.Filter != nil && !isAllFilter(params.Filter)
	totalDocs := float64(params.TotalDocs)
	if totalDocs < 1 {
		totalDocs = 1
	}

	// Calculate combined selectivity for all filter predicates
	pTotal := calculateSelectivity(params.Filter, params.Indexes, totalDocs, params.FieldBounds)

	estimatedYield := totalDocs * pTotal

	// Collect all candidate plans for explain output (skipped when the
	// caller never reads it: CountOnly, NoExplain)
	collectExplain := !params.CountOnly && !params.NoExplain
	var candidates []CandidatePlan
	if collectExplain {
		candidates = make([]CandidatePlan, 0, len(params.Indexes)+1)
	}

	// ---- Plan A: Full Collection Scan ----
	// Primary-key bounds restrict the scan itself (FullScanIter.nextWithBounds):
	// fixed ids are point lookups, a range seeks the data B-tree to its start
	// and stops at its end, so the scan reads only the fraction the range
	// covers — measured the same way as an index range.
	fullScanDocs := totalDocs
	idBoundsSeek := false
	if len(params.IDBounds) > 0 {
		if AllBoundsFixed(params.IDBounds) {
			fullScanDocs = float64(len(params.IDBounds))
			idBoundsSeek = true
			if fullScanDocs < estimatedYield {
				estimatedYield = fullScanDocs
			}
		} else if params.Tx != nil && params.DataNs != nil {
			cur := params.Tx.NewCursor(params.DataNs)
			f := rangeFraction(cur, params.IDBounds)
			cur.Close()
			if f > 0 {
				fullScanDocs = max(f*totalDocs, 1)
				estimatedYield = max(fullScanDocs*pTotal, 1)
			}
		}
	}
	// FullScan naturally reads in primary-key order, so sorting by the primary
	// key is free.
	fullScanNeedSort := needSort
	if needSort {
		fields := params.sortFields()
		pk := params.PrimaryKey
		if pk == "" {
			pk = "id"
		}
		if len(fields) == 1 && fields[0].Field == pk {
			fullScanNeedSort = false
		}
	}
	// When FullScan provides id-order (no sort needed) and there's a LIMIT,
	// we only need to scan enough docs to find `limit` matching rows.
	fullScanEffective := fullScanDocs
	if !fullScanNeedSort && (params.Limit > 0 || params.Offset > 0) {
		needed := float64(params.Limit + params.Offset)
		if pTotal > 0 && pTotal < 1.0 {
			// Scan needed/selectivity docs on average to find enough matches
			needed = needed / pTotal
		}
		if needed < fullScanDocs {
			fullScanEffective = needed
		}
	}
	// A LIMIT bounds every in-memory sort to a heap of limit+offset rows.
	topK := float64(sortTopK(params))
	fullScanCost := computeFullScanCost(fullScanEffective, estimatedYield, fullScanNeedSort, idBoundsSeek, topK)

	if collectExplain {
		fse := fullScanEffective
		candidates = append(candidates, CandidatePlan{
			Name:    "FullScan",
			Cost:    fullScanCost,
			EstRows: fse,
			details: func() string { return formatFullScanDetails(fse, estimatedYield, fullScanNeedSort, idBoundsSeek, topK) },
		})
	}

	bestPlanName := "FullScan"
	bestCost := fullScanCost
	var bestIndex *CBOIndex

	// Build hint lookup (skip allocation when no hints)
	var hintBoosts map[string]int
	if len(params.IndexHints) > 0 {
		hintBoosts = make(map[string]int, len(params.IndexHints))
		for _, h := range params.IndexHints {
			hintBoosts[h.IndexName] = h.Boost
		}
	}

	// Compute per-field selectivity from single-field indexes with sketches.
	// This allows compound indexes with partial bounds to get accurate estimates.
	// Use inline array to avoid map allocation for typical queries.
	var fieldSelBuf [8]fieldSelEntry
	nFieldSel := 0
	for i := range params.Indexes {
		idx := &params.Indexes[i]
		if len(idx.Info.FieldNames) == 1 && idx.PointLookup && len(idx.Bounds) > 0 {
			var est float64
			if idx.Info.Unique && !idx.Info.Sparse {
				// Each equality bound matches at most one document (see
				// uniqueFullKeyDocs) — no sketch needed. Sparse is excluded:
				// a sparse index drops docs missing the field, so eq-null
				// bounds can match far more documents than the index has
				// entries.
				est = float64(len(idx.Bounds))
			} else if idx.Sketch != nil {
				// Bounds are in stored key space already; a multi-point set
				// matches the sum of its points.
				for _, b := range idx.Bounds {
					est += float64(idx.Sketch.Estimate(0, b.Start))
				}
			}
			if est > 0 && nFieldSel < len(fieldSelBuf) {
				fieldSelBuf[nFieldSel] = fieldSelEntry{
					field: idx.Info.FieldNames[0],
					sel:   est / totalDocs,
				}
				nFieldSel++
			}
		}
	}
	var fieldSelectivity []fieldSelEntry
	if nFieldSel > 0 {
		fieldSelectivity = fieldSelBuf[:nFieldSel]
	}

	// ---- Plan B: Index Seek (Filtering Priority) ----
	for i := range params.Indexes {
		idx := &params.Indexes[i]
		if len(idx.Bounds) == 0 && !PresenceScan(idx, params.Filter) {
			continue
		}
		// A sparse index omits documents missing any of its fields, so it can
		// only answer a query that constrains every field to exist — otherwise
		// seeking it would silently drop matching rows.
		if !sparseIndexComplete(idx, params.Filter) {
			continue
		}

		// Estimate docs matching this index seek
		e := estimateIndexDocsWithFieldSel(idx, totalDocs, fieldSelectivity)
		if e < 1 {
			e = 1
		}

		// Remaining filter selectivity after index seek. e counts fetched
		// entries and may exceed the collection on a multikey index; the rows
		// that reach a sort are deduped documents, so the yield is capped at
		// the collection too.
		idxSel := selectivityForIndex(idx, totalDocs)
		filteredYield := e * (pTotal / idxSel)
		if filteredYield < 1 {
			filteredYield = 1
		}
		if filteredYield > e {
			filteredYield = e
		}
		if filteredYield > totalDocs {
			filteredYield = totalDocs
		}

		// Index seek cost: B-tree seeks (one per bound) + fetch only matching docs + evaluate filter
		// The key advantage is that e << totalDocs for selective queries
		fetchCost := indexFetchCost(totalDocs)
		nSeeks := float64(len(idx.Bounds))
		if nSeeks < 1 {
			nSeeks = 1
		}
		seekCost := (nSeeks * CostIndexSeek) + (e * fetchCost) + (e * CostFilter)
		rows := e // the rows the chain visits, for the explain report
		walkRows, presenceCount := 0.0, false
		if len(idx.Bounds) == 0 {
			// A presence scan walks every entry of the index, where a seek
			// lands inside its bounds.
			walkRows = e
			seekCost += walkRows * CostSeqRead
			// When only counting and the filter is nothing but {$exists:true}
			// on the index's fields, the index's documents ARE the answer: no
			// fetch, no filter.
			presenceCount = params.CountOnly && presenceCoversFilter(idx, params.Filter)
			if presenceCount {
				seekCost = (nSeeks * CostIndexSeek) + (walkRows * CostSeqRead)
			}
		}

		// Covering count: when only counting and this index covers the filter with
		// equality bounds, no document fetch or filter evaluation is needed.
		// Cost is just the index traversal (sequential reads through the index).
		isCovering := params.CountOnly && idx.PointLookup && indexCoversFilter(idx, params.Filter)
		if isCovering {
			seekCost = (nSeeks * CostIndexSeek) + (e * CostSeqRead)
		}

		// With a LIMIT the chain stops early: an unsorted seek, or one whose
		// index provides the order, fetches limit/scanSel rows for the
		// LimitIter to see limit matches (the credit FullScan gets through
		// fullScanEffective, the logic Plan C applies), after the stretch an
		// ordered candidate walks before its first possible match
		// (orderedLeadIn).
		if params.Limit > 0 && (!needSort || idx.ExactSort) && !isCovering && !presenceCount {
			scanSel := pTotal / idxSel
			if scanSel > 1.0 {
				scanSel = 1.0
			}
			if scanSel <= 0 {
				scanSel = 0.0001
			}
			s := orderedLeadIn(params, idx) + float64(params.Limit+params.Offset)/scanSel
			if s > e {
				s = e
			}
			if s < 1 {
				s = 1
			}
			seekCost = (nSeeks * CostIndexSeek) + (s * fetchCost) + (s * CostFilter)
			rows, walkRows = s, 0
		}

		seekSortCost := 0.0
		if needSort && !idx.ExactSort && !presenceCount {
			seekSortCost = boundedSortCost(filteredYield, topK)
			seekCost += seekSortCost
		}
		// No sort cost if the index also covers the sort

		// Apply index hint boost (negative cost adjustment)
		if boost, ok := hintBoosts[idx.Info.Name]; ok {
			seekCost -= float64(boost)
		}

		if collectExplain {
			seekNS, seekE, seekFetchCost, seekSC, seekWalk := nSeeks, rows, fetchCost, seekSortCost, walkRows
			candidates = append(candidates, CandidatePlan{
				Name:    idx.candidateName("IndexSeek"),
				Cost:    seekCost,
				EstRows: rows,
				details: func() string { return formatSeekDetails(seekNS, seekE, seekFetchCost, seekSC, seekWalk) },
			})
		}

		isBetter := seekCost < bestCost
		if !isBetter && seekCost == bestCost {
			// Tie-breaking: prefer index seek over full scan, unique over
			// non-unique, then the lower index name. The name rung is what makes
			// the choice independent of the order params.Indexes arrives in: a
			// live collection lists its indexes in creation order while a reopened
			// one reads them back from the catalog in name order, so without it an
			// exact cost tie resolves differently before and after a restart.
			// Names are unique within a collection, so this is a total order —
			// an exact tie resolves identically in every session.
			//
			// This rung covers exact ties ONLY. Index order still reaches the plan
			// through calculateSelectivity, which prices each filter field by
			// whichever index claims it first, so two sessions can compute
			// different costs and never reach a tie at all.
			switch {
			case bestPlanName == "FullScan":
				isBetter = true
			case bestPlanName == "IndexSeek" && bestIndex != nil:
				if idx.Info.Unique != bestIndex.Info.Unique {
					isBetter = idx.Info.Unique
				} else {
					isBetter = idx.Info.Name < bestIndex.Info.Name
				}
			}
		}
		if isBetter {
			bestCost = seekCost
			bestPlanName = "IndexSeek"
			bestIndex = idx
		}
	}

	// ---- Plan C: Index Scan (Sorting Priority) ----
	// Consider when an index covers the sort order, with or without LIMIT.
	if needSort {
		for i := range params.Indexes {
			idx := &params.Indexes[i]
			if !idx.ExactSort {
				continue
			}
			// Same sparse-completeness gate as Plan B: a sparse index that omits
			// some matching document must not drive the scan even when it covers
			// the sort order (e.g. Sort(a) over an unconstrained sparse index on a
			// would drop every document missing a).
			if !sparseIndexComplete(idx, params.Filter) {
				continue
			}

			fetchCost := indexFetchCost(totalDocs)

			// When the index has bounds (e.g. compound index with equality prefix),
			// the scan only visits entries matching those bounds. The selectivity
			// of the remaining filter within the bounded range is higher.
			idxSel := selectivityForIndex(idx, totalDocs)
			// Effective selectivity within the index range
			scanSel := pTotal / idxSel
			if scanSel > 1.0 {
				scanSel = 1.0
			}
			if scanSel <= 0 {
				scanSel = 0.0001
			}
			// Population to scan: bounded by index selectivity
			scanPopulation := totalDocs * idxSel
			if scanPopulation < 1 {
				scanPopulation = 1
			}
			// idxSel counts documents; the walk is over ENTRIES, each fetched
			// on a single-field chain (see estimateIndexDocsWithFieldSel), so a
			// fan-out index scans more rows than documents, and a LIMIT needs
			// proportionally more of them.
			entriesPerDoc := 1.0
			entries := scanPopulation
			if len(idx.Bounds) == 0 {
				entries = indexEntries(idx, totalDocs)
			} else if idx.rangeSel > 0 {
				entries = idx.rangeSel * indexEntries(idx, totalDocs)
			}
			if entries > scanPopulation {
				entriesPerDoc = entries / scanPopulation
				scanPopulation = entries
			}

			// Check if non-bound index fields cover filter conditions.
			// When they do, IndexFilterIter can check values from the key tuple
			// and only fetch documents for matching entries.
			coverFilters := coveringFilterFields(idx, params.FieldBounds)
			coverSel := coveringFilterSelectivity(coverFilters, idx, fieldSelectivity)

			var scanCost float64
			var scanRows float64
			if params.Limit > 0 {
				// With LIMIT: expected rows to scan = LIMIT / scanSel entries per
				// matching document, after an ordered candidate's lead-in,
				// capped at scanPopulation
				s := orderedLeadIn(params, idx) + float64(params.Limit+params.Offset)/scanSel*entriesPerDoc
				if s > scanPopulation {
					s = scanPopulation
				}
				if s < 1 {
					s = 1
				}
				scanRows = s
				if len(coverFilters) > 0 {
					// Covering filter: sequential index reads + fetch only matching docs
					scanCost = (s * CostSeqRead) + (s * coverSel * fetchCost) + (s * CostFilter)
				} else {
					scanCost = (s * CostIndexSeek) + (s * fetchCost) + (s * CostFilter)
				}
			} else {
				// Without LIMIT: scan all docs in the index range (no sort penalty)
				scanRows = scanPopulation
				if len(coverFilters) > 0 {
					// Covering filter: sequential index reads + fetch only matching docs
					scanCost = (scanPopulation * CostSeqRead) + (scanPopulation * coverSel * fetchCost) + (scanPopulation * CostFilter)
				} else {
					scanCost = (scanPopulation * CostIndexSeek) + (scanPopulation * fetchCost) + (scanPopulation * CostFilter)
				}
			}
			// No sort penalty since index provides order

			// Apply index hint boost
			if boost, ok := hintBoosts[idx.Info.Name]; ok {
				scanCost -= float64(boost)
			}

			if collectExplain {
				scanSR, scanFC, scanHL := scanRows, fetchCost, params.Limit > 0
				candidates = append(candidates, CandidatePlan{
					Name:    idx.candidateName("IndexScan"),
					Cost:    scanCost,
					EstRows: scanRows,
					details: func() string { return formatScanDetails(scanSR, scanFC, scanHL) },
				})
			}

			isBetter := scanCost < bestCost
			if !isBetter && scanCost == bestCost &&
				bestPlanName == "IndexScan" && bestIndex != nil {
				// Same index-order independence as Plan B. A tie against a
				// FullScan or IndexSeek incumbent keeps the existing preference;
				// only scan-vs-scan was decided by slice position.
				isBetter = idx.Info.Name < bestIndex.Info.Name
			}
			if isBetter {
				bestCost = scanCost
				bestPlanName = "IndexScan"
				bestIndex = idx
			}
		}
	}

	// Build the iterator chain for the chosen plan
	var root Iterator
	indexName := ""

	switch bestPlanName {
	case "IndexSeek":
		root = buildIndexSeekChain(params, bestIndex, needFilter, needSort)
		indexName = bestIndex.Info.Name
	case "IndexScan":
		root = buildIndexScanChain(params, bestIndex, needFilter)
		indexName = bestIndex.Info.Name
	default: // "FullScan"
		root = buildFullScanChain(params, needFilter, needSort)
	}

	// Apply limit/offset
	if params.Limit > 0 || params.Offset > 0 {
		offset := params.Offset
		if fsi, ok := root.(*FullScanIter); ok && fsi.Offset > 0 {
			offset = 0 // FullScanIter handles offset via cursor-level batch skip
		}
		root = &LimitIter{
			Source: root,
			Limit:  params.Limit,
			Offset: offset,
		}
	}

	// Sort candidates by cost ascending (skip when not collecting explain)
	if collectExplain {
		slices.SortFunc(candidates, compareCandidates)
	}

	plan := &Plan{
		Root:      root,
		Name:      bestPlanName,
		Cost:      bestCost,
		IndexName: indexName,
		Ordered:   bestIndex != nil && indexName != "" && bestIndex.Ordered,
		Explain: ExplainInfo{
			TotalDocs:   params.TotalDocs,
			Selectivity: pTotal,
			Candidates:  candidates,
			ChosenIndex: indexName,
		},
	}

	// Wire plan reference into FilterIter/FetchIter instances for doc value caching
	setPlanRef(root, plan)

	return plan
}

// buildVectorPlan builds the iterator chain for a $knn query:
//
//	VectorIter(ef) -> [FilterIter(residual)] -> LimitIter{Limit:K} -> [SortIter] -> [LimitIter{Offset,Limit}]
//
// The ANN search is the only source. The semantics are filter → cut-to-k →
// sort → page: the residual filter (everything except the $knn clause —
// including any _distance threshold and additional field predicates) runs over
// the _distance-decorated candidates in the source's (distance, docId) order,
// the k-cut then bounds the denoted set to the K nearest survivors, and only
// that set is sorted and paginated. The k-cut sits BEFORE the user sort by
// design — "k selects, Sort orders, Limit paginates" — so the same K documents
// are denoted regardless of presentation order, on every verb.
//
// (LimitIter is not an offsetSkipper, so no pushed-down skip can corrupt the
// k-cut; Count's LimitIter.CountDistinct fast path computes correctly over the
// stacked shape.)
func buildVectorPlan(params *PlanParams) *Plan {
	dataCS := &CursorSource{Tx: params.Tx, Ns: params.DataNs}
	source := &VectorIter{
		Spec: params.Vector,
		Data: dataCS,
		Buf:  params.Buf,
	}
	return buildSearchPlan(params, dataCS, source, params.Vector.K, "KnnSearch", params.Vector.IndexName)
}

// buildFtsPlan builds the iterator chain for a full-text query:
//
//	FtsIter -> [FilterIter(residual)] -> [SortIter] -> [LimitIter]
//
// The BM25 search is the only source. The residual filter (everything except the
// $text clause) and the sort run as ordinary downstream stages over the
// _score-decorated candidate documents. With no sort (or a relevance/textScore
// sort, which the caller maps to nil), the FtsIter's Ordered score-descending
// stream flows straight to LimitIter — no SortIter. An explicit sort on a real
// field inserts a SortIter that re-orders the candidates.
func buildFtsPlan(params *PlanParams) *Plan {
	dataCS := &CursorSource{Tx: params.Tx, Ns: params.DataNs}
	source := &FtsIter{
		Spec:     params.Fts,
		Data:     dataCS,
		Buf:      params.Buf,
		IDBounds: params.IDBounds,
	}
	return buildSearchPlan(params, dataCS, source, 0, "FtsSearch", params.Fts.IndexName)
}

// buildSearchPlan assembles the shared downstream chain of the search-source
// plans (vector/fts):
//
//	source -> [FilterIter(residual)] -> [LimitIter{Limit:kLimit}] -> [SortIter] -> [LimitIter{Offset,Limit}]
//
// kLimit > 0 inserts the vector k-cut between the residual filter and the user
// sort; fts passes 0 (no cut — FtsIter's stream is already score-ordered).
func buildSearchPlan(params *PlanParams, dataCS *CursorSource, source Iterator, kLimit int, name, indexName string) *Plan {
	root := source
	if params.Filter != nil && !isAllFilter(params.Filter) {
		root = &FilterIter{Source: root, Data: dataCS, Filter: params.Filter, Buf: params.Buf}
	}
	if kLimit > 0 {
		root = &LimitIter{Source: root, Limit: kLimit}
	}
	if params.Sorter != nil {
		root = &SortIter{
			Source: root,
			Data:   dataCS,
			Sorter: params.Sorter,
			Buf:    params.Buf,
			TopK:   sortTopK(params),
		}
	}
	if params.Limit > 0 || params.Offset > 0 {
		root = &LimitIter{Source: root, Limit: params.Limit, Offset: params.Offset}
	}

	plan := &Plan{Root: root, Name: name, IndexName: indexName}
	setPlanRef(root, plan)
	return plan
}

// computeFullScanCost computes the cost for a full collection scan.
// For collections above the sequential-read threshold, cursor reads are cheaper
// than random B-tree point lookups, so we use CostScanDoc instead of CostDocFetch.
// For small collections, B-tree depth is shallow and both access patterns
// have similar cost, so we use CostDocFetch.
// When idBoundsSeek is true, the scan does random point lookups (not sequential),
// so CostDocFetch is used regardless of collection size.
func computeFullScanCost(totalDocs, estimatedYield float64, needSort, idBoundsSeek bool, topK float64) float64 {
	perDocCost := CostDocFetch
	if totalDocs > 500 && !idBoundsSeek {
		perDocCost = CostScanDoc
	}
	cost := (totalDocs * perDocCost) + (totalDocs * CostFilter)
	if needSort {
		// A full-scan sort must materialize the filtered rows into a slice before
		// it can order them: a linear Go allocation/GC cost the n*log2(n) swap term
		// alone understates. Charging it here lets an order-providing index scan win
		// for selective or LIMIT-capped queries, while the index scan's own
		// per-row fetch cost still protects the poorly-selective case.
		cost += inMemorySortCost(estimatedYield, topK)
	}
	return cost
}

// indexFetchCost returns the per-doc cost for random B-tree point lookups.
// Random lookups cost more than sequential reads, but internal B-tree nodes
// are typically cached, so the penalty is moderate regardless of collection size.
func indexFetchCost(totalDocs float64) float64 {
	return CostDocFetch
}

// sortCost computes the sort cost using n*log2(n)*CostSortSwap.
func sortCost(n float64) float64 {
	if n <= 1 {
		return 0
	}
	return n * math.Log2(n) * CostSortSwap
}

// boundedSortCost prices an in-memory sort of n rows: n·log2(n) swaps, or
// n·log2(topK+1) when a LIMIT keeps only the top topK rows in a heap
// (SortIter's bounded heap, sortTopK) — each row then costs one insert into
// a heap that never grows past topK, a fraction of a fetch, where the full
// sort charged about a fetch per row.
func boundedSortCost(n, topK float64) float64 {
	if topK > 0 && topK < n {
		return n * math.Log2(topK+1) * CostSortSwap
	}
	return sortCost(n)
}

// sortKept is the number of rows an in-memory sort of n rows holds: all of
// them, or the heap's topK under a LIMIT.
func sortKept(n, topK float64) float64 {
	if topK > 0 && topK < n {
		return topK
	}
	return n
}

// inMemorySortCost is boundedSortCost plus the materialization of the rows
// the sort keeps (CostMaterialize).
func inMemorySortCost(n, topK float64) float64 {
	return boundedSortCost(n, topK) + sortKept(n, topK)*CostMaterialize
}

// sortTopK returns the bounded heap size for an in-memory SortIter.
//
// The bounded max-heap optimization (keep only the smallest Limit+Offset rows)
// is sound ONLY when a finite Limit caps the result window. With Limit == 0 the
// caller wants the full result tail past Offset, so the heap must be unbounded
// (TopK == 0 → full sort): a heap sized to just Offset would retain exactly the
// rows the subsequent LimitIter then skips, yielding zero results. See the
// offset-without-limit regression in offset/limit tests.
func sortTopK(params *PlanParams) int {
	if params.Limit > 0 {
		return params.Limit + params.Offset
	}
	return 0
}

// calculateSelectivity computes the combined selectivity for all filter predicates.
func calculateSelectivity(filter query.Filter, indexes []CBOIndex, totalDocs float64, br *BoundsResult) float64 {
	if filter == nil || isAllFilter(filter) {
		return 1.0
	}

	pTotal := 1.0
