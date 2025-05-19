package quarrydb

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// ModifyResult represents the result of a modification operation.
type ModifyResult struct {
	// Matched is the number of documents matched by the query.
	Matched int

	// Modified is the number of documents that were actually modified.
	Modified int
}

// Query represents a query on a collection.
type Query interface {

	// Limit sets the maximum number of documents to return.
	Limit(limit uint) Query

	// Offset sets the number of documents to skip before starting to return results.
	Offset(offset uint) Query

	// Sort sets the sort order for the query results.
	Sort(sort ...any) Query

	// IndexHint adds or removes boost for some indexes
	IndexHint(hints ...IndexHint) Query

	// Iter executes the query and returns an Iterator for the results. See
	// Iterator for the mutation-while-iterating contract (undefined,
	// SQLite-style).
	Iter(ctx context.Context) (Iterator, error)

	// Count returns the number of documents matching the query.
	Count(ctx context.Context) (count int, err error)

	// Update modifies documents matching the query.
	Update(ctx context.Context, modifier any) (res ModifyResult, err error)

	// Delete removes documents matching the query.
	Delete(ctx context.Context) (res ModifyResult, err error)

	// Explain provides the query execution plan.
	Explain(ctx context.Context) (explain Explain, err error)
}

type Explain struct {
	Sql string

	// Rich explain output: multi-line plan with cost breakdown and candidates
	Plan string

	Indexes []IndexExplain
}

type IndexExplain struct {
	Name string
	Cost float64 // CBO computed cost
	Used bool
}

type IndexHint struct {
	IndexName string
	Boost     int
}

type collQuery struct {
	c *collection

	cond query.Filter
	sort query.Sort

	limit, offset uint

	indexHints []IndexHint

	// lookupSource: the query feeds an aggregation whose $lookup reads the
	// collection through the iterator's transaction (aggQuery.iterRest).
	// Its plan is built even for a filter that provably matches nothing,
	// so that the transaction knows the iterator (iterOpened) and refuses
	// to drop the collection under it (collection.droppable).
	lookupSource bool

	// srcValidatedFor memoizes validateSources for the schema version it
	// passed against: the verbs validate before their unsatisfiable()
	// short-circuit and compilePlan validates again — without the memo a $knn
	// query would pay the guard walks (and a throwaway detection) twice more
	// per verb. It is bound to the version, not a bool: the pre-transaction
	// pass may run against the cached head, and a verdict reached there must
	// not stand for the version the transaction resolves when a peer's DDL
	// sits between them (a vector index created there would let the legacy
	// clause through as a literal comparison). Only the VERDICT is cached,
	// never the detected spec: the spec's Search closure captures the resolved
	// index handle, and which one that is depends on the verb's transaction —
	// see detectKnnQuery. A collQuery is a single-use builder (never shared
	// across goroutines), so a plain field suffices.
	srcValidatedFor *collSchema

	err error
}

func (q *collQuery) Cond(filter any) Query {
	var err error
	if q.cond, err = query.ParseCondition(filter); err != nil {
		q.err = errors.Join(err)
	}
	return q
}

func (q *collQuery) Limit(limit uint) Query {
	q.limit = limit
	return q
}

func (q *collQuery) Offset(offset uint) Query {
	q.offset = offset
	return q
}

func (q *collQuery) IndexHint(hints ...IndexHint) Query {
	q.indexHints = hints
	return q
}

func (q *collQuery) Sort(sorts ...any) Query {
	var err error
	if q.sort, err = query.ParseSort(sorts...); err != nil {
		q.err = errors.Join(err)
	}
	return q
}

// plannableIndexes drops the indexes whose entries are of an outdated format
// (idx.outdated) from a version's set: those are not what the current code
// derives, so a seek over them can miss documents. Stats and Explain still
// report them.
func plannableIndexes(idxs []*index) []*index {
	for i, idx := range idxs {
		if !idx.outdated {
			continue
		}
		kept := make([]*index, 0, len(idxs)-1)
		kept = append(kept, idxs[:i]...)
		for _, idx := range idxs[i+1:] {
			if !idx.outdated {
				kept = append(kept, idx)
			}
		}
		return kept
	}
	return idxs
}

// planOpts are the only per-verb compilation knobs. Everything else about
// access-path selection is shared — a divergence here needs written rationale
// (the SQLite shape: one WHERE/ORDER BY code generator, verb-specific only at
// the row sink).
type planOpts struct {
	countOnly      bool // Count: PlanParams.CountOnly, Sorter forced nil (a count is order-invariant)
	forWrite       bool // Update/Delete: unbounded-sort elision
	needSidecars   bool // Iter only: keep the BM25/_distance sidecars for Iterator.Score()/Distance()
	exactTotalDocs bool // Explain only: docCountExact (human-facing TotalDocs)
	wantCandidates bool // Explain only: return the CBO candidate report even on fts/vector paths
}

// validateSources runs the source-detection guards against the schema
// version s: the legacy-clause rejection, the _distance placement rule, the
// $knn/$text exclusion, and the full $knn detection walk (placement, argument
// validation, index resolution, dim check — detection is the ONLY validation
// programmatic consumers ever see).
//
// The verbs call this BEFORE their unsatisfiable() short-circuit, and so
// before their transaction (validateSourcesIn): an invalid source must error
// identically on every verb, not return 0/nil wherever an unrelated $in:[]
// happens to make the filter unsatisfiable.
func (q *collQuery) validateSources(s *collSchema) error {
	if q.srcValidatedFor == s {
		return nil
	}
	if err := rejectLegacyVectorClause(q.cond, s.vindexes); err != nil {
		return err
	}
	hasKnn := query.ContainsKnn(q.cond)
	// _distance is synthetic and only produced by a $knn search: referencing it
	// with no $knn (in filter or sort) is an error rather than a silent
	// match-everything / sort-on-nothing.
	if !hasKnn && (filterRefsField(q.cond, qplanner.DistanceField) || sortRefsField(q.sort, qplanner.DistanceField)) {
		return ErrDistanceWithoutVector
	}
	if hasKnn {
		if query.ContainsText(q.cond) {
			return ErrKnnWithText
		}
		if _, _, err := q.detectKnnQuery(s); err != nil {
			return err
		}
	}
	q.srcValidatedFor = s
	return nil
}

// validateSourcesIn is validateSources for a verb about to run in ctx, with
// the schema that verb will work with (collection.schemaFor). A source error
// ends the verb, so one that depends on the schema and was found against the
// unverified cached head is re-checked against the committed schema first: a
// peer's DDL — the index dropped and recreated in another mode, say — would
// otherwise keep the verb failing with the stale verdict (ErrNoVectorIndex,
// ErrVectorIndexUnsupported) until some other operation of this process
// happens to observe it. The success path stays transaction-free.
func (q *collQuery) validateSourcesIn(ctx context.Context) error {
	s, verified, err := q.c.schemaFor(ctx)
	if err != nil {
		return err
	}
	err = q.validateSources(s)
	if err == nil || verified || !schemaDependent(err) {
		return err
	}
	fresh, ferr := q.c.committedSchema(ctx)
	if ferr != nil {
		return ferr
	}
	if fresh == s {
		return err
	}
	return q.validateSources(fresh)
}

// schemaDependent reports whether a source-validation error can change with
// the schema version — index resolution and the legacy-clause guard — as
// opposed to the shape of the query itself.
func schemaDependent(err error) bool {
	return errors.Is(err, ErrNoVectorIndex) || errors.Is(err, ErrAmbiguousVectorIndex) ||
		errors.Is(err, ErrVectorIndexUnsupported) || errors.Is(err, ErrLegacyVectorClause) ||
		errors.Is(err, ErrInvalidVectorQuery) // the dim check reads the index
}

// writeSorter applies the write-verb sorter rule: ordering decides WHICH
// documents a Limit/Offset window selects, so a BOUNDED write must plan with
// the sorter exactly like the equivalent read. Without a window the selected
// set is order-invariant, and the sorter would only add a full
// materialize-and-sort inside the write transaction — so it is elided.
// Trade-off (deliberate): the order an unbounded Update applies its modifier
// in is left to the plan, so transient unique-index collisions under e.g.
// {$inc} are not caller-controllable; a caller that needs a deterministic
// application order must bound the write.
func (q *collQuery) writeSorter(opts planOpts) query.Sort {
	if opts.countOnly || (opts.forWrite && q.limit == 0 && q.offset == 0) {
		return nil
	}
	return q.sort
}

// sortFields is the sort's field list, resolved once per planning pass:
// Sort.Fields allocates, and the candidates' sort flags, the ordered channel
// and the planner all read it.
func (q *collQuery) sortFields() []query.SortField {
	if q.sort == nil {
		return nil
	}
	return q.sort.Fields()
}

// compilePlan is the single query compiler shared by the verbs. It owns the
// source guards (validateSources), $text detection (detectFtsQuery +
// ftsSorter), $knn detection (detectKnnQuery), and CBO input assembly
// (buildBoundsResult, buildCBOIndexesInto, buildIndexHints,
// docCountForPlan/docCountExact) — so every verb selects the same documents
// for the same query by construction. A source not reachable from here is not
// reachable at all.
//
// btx MUST be the snapshot the plan executes on: the multikey-flag probe in
// buildCBOIndexesInto and the bounds interpolation read it. s is the schema
// version resolved for btx. The caller owns resolve()/unsatisfiable() gating,
// tx and buf lifetimes, and the sink. cbo is non-nil only when
// opts.wantCandidates (Explain's index report).
func (q *collQuery) compilePlan(ctx context.Context, btx *btree.ReadTx, s *collSchema, buf *syncpool.DocBuffer,
	idBounds query.Bounds, opts planOpts) (plan *qplanner.Plan, cbo []qplanner.CBOIndex, err error) {

	// The unconditional source guards. The verbs already ran these (before
	// their unsatisfiable() short-circuit); re-run here so compilePlan is safe
	// for any future caller — the guards are cheap tree walks.
	if err = q.validateSources(s); err != nil {
		return nil, nil, err
	}
	q.c.refreshSketches(btx, s)

	// $text drives the query when present (CBO bypassed). The residual filter
	// runs as a downstream FilterIter; a relevance/textScore sort is the
	// FtsIter's intrinsic order, a real-field sort inserts a SortIter.
	ftsSpec, ftsResidual, err := q.detectFtsQuery(s)
	if err != nil {
		return nil, nil, err
	}
	if ftsSpec != nil {
		// Read-your-writes: inside an ambient write tx the pending full-text
		// postings buffer is flushed before the search, so a $text read sees
		// the tx's own uncommitted writes — the same view the savepoint path
		// gives the write verbs. One entry point, one visibility rule; a
		// rollback still discards everything (resetAllFtsPending).
		if err = q.c.db.flushAmbientFtsPending(ctx); err != nil {
			return nil, nil, err
		}
		// The score sidecar/decoration is needed by the public iterator, or by
		// a residual that reads the _score virtual field on any verb.
		ftsSpec.NeedScores = opts.needSidecars || filterRefsField(ftsResidual, qplanner.ScoreField) ||
			sortRefsField(q.sort, qplanner.ScoreField)
		// countOnly is sound without ordering: FtsIter emits one aggregate per
		// doc (duplicate-free), and the distinct count is order-invariant.
		sorter := ftsSorter(q.writeSorter(opts))
		// CBO inputs for the driver/probe cost decision: the residual's index
		// candidates and the exact per-term stats of the $text predicate.
		// Bounds are computed over q.cond — Text contributes none, so the
		// residual predicates' bounds come out identical. A query that can
		// have no probe candidate (no residual to bound an index, no fixed pk
		// restriction) skips all of it — the unrestricted hot shape pays
		// nothing over the pre-CBO driver path.
		params := &qplanner.PlanParams{
			Tx:         btx,
			DataNs:     s.ns,
			Filter:     ftsResidual,
			Sorter:     sorter,
			IDBounds:   idBounds,
			PrimaryKey: q.c.primaryKey,
			Limit:      int(q.limit),
			Offset:     int(q.offset),
			Buf:        buf,
			IndexHints: q.buildIndexHints(),
			CountOnly:  opts.countOnly,
			NoExplain:  !opts.wantCandidates,
			Fts:        ftsSpec,
		}
		probePossible := q.fillProbeInputs(btx, s, ftsResidual, sorter != nil, opts, params)
		// With no probe form the stats price nothing: compute them for
		// Explain only.
		if probePossible && ftsSpec.StatsFn != nil && (ftsSpec.Probe != nil || opts.wantCandidates) {
			// A stats failure only disables the probe form (Valid stays
			// false); the driver plan needs none of it.
			if st, serr := ftsSpec.StatsFn(btx); serr == nil {
				ftsSpec.Stats = st
			}
		}
		plan = qplanner.BuildPlan(params)
		if opts.wantCandidates {
			cbo = params.Indexes
		}
		return plan, cbo, nil
	}

	// $knn drives the query when present (CBO bypassed): the ANN search is the
	// sole source on EVERY verb — filter → cut-to-k → sort → page. The blast
	// radius of a write is k, a number the caller typed into the clause, so no
	// verb rejects $knn. No default distance SortIter: the source is
	// TotallyOrdered ((distance, docId) ascending), so with no explicit sort
	// the k-cut streams straight through.
	vspec, residual, err := q.detectKnnQuery(s)
	if err != nil {
		return nil, nil, err
	}
	if vspec != nil {
		vspec.NeedDistances = opts.needSidecars
		// CBO inputs for the ANN-driver / exact-probe cost decision — same
		// assembly and same no-candidate skip as the $text branch.
		params := &qplanner.PlanParams{
			Tx:         btx,
			DataNs:     s.ns,
			Filter:     residual,
			Sorter:     q.writeSorter(opts),
			IDBounds:   idBounds,
			PrimaryKey: q.c.primaryKey,
			Limit:      int(q.limit),
			Offset:     int(q.offset),
			Buf:        buf,
			IndexHints: q.buildIndexHints(),
			CountOnly:  opts.countOnly,
			NoExplain:  !opts.wantCandidates,
			Vector:     vspec,
		}
		q.fillProbeInputs(btx, s, residual, false, opts, params)
		plan = qplanner.BuildPlan(params)
		if opts.wantCandidates {
			cbo = params.Indexes
		}
		return plan, cbo, nil
	}

	// CBO path. Bounds and candidates are built against btx: the
	// multikey-flag probe gating tight seek bounds must read the same
	// snapshot the scan executes on.
	sorter := q.writeSorter(opts)
	visible := s.indexes
	idxs := plannableIndexes(visible)
	// The estimate reads the candidates' sketches; with every range index
	// outdated it falls back to an outdated one's, advisory and better than
	// none.
	countIdxs := idxs
	if len(countIdxs) == 0 {
		countIdxs = visible
	}
	totalDocs := q.docCountForPlan(btx, s, countIdxs)
	if opts.exactTotalDocs {
		totalDocs = q.docCountExact(btx, s, countIdxs)
	}
	sortFields := q.sortFields()
	br := q.buildBoundsResult(idxs, btx, totalDocs, sorter != nil, sortFields)
	cboIndexes := q.buildCBOIndexesInto(nil, &br, idxs, btx, opts.countOnly, totalDocs, sortFields)
	// sorter is q.sort or nil (writeSorter), so its fields are these.
	var planSortFields []query.SortField
	if sorter != nil {
		planSortFields = sortFields
	}
	plan = qplanner.BuildPlan(&qplanner.PlanParams{
		Tx:          btx,
		DataNs:      s.ns,
		Filter:      q.cond,
		Sorter:      sorter,
		SortFields:  planSortFields,
		IDBounds:    idBounds,
		PrimaryKey:  q.c.primaryKey,
		Limit:       int(q.limit),
		Offset:      int(q.offset),
		Buf:         buf,
		TotalDocs:   totalDocs,
		Indexes:     cboIndexes,
		IndexHints:  q.buildIndexHints(),
		CountOnly:   opts.countOnly,
		NoExplain:   !opts.wantCandidates,
		FieldBounds: &br,
	})
	if opts.wantCandidates {
		cbo = cboIndexes
	}
	return plan, cbo, nil
}

func (q *collQuery) Iter(ctx context.Context) (iter Iterator, err error) {
	if err = q.c.alive(); err != nil {
		return
	}
	qb, err := q.makeQuery()
	if err != nil {
		return
	}

	// Source validation precedes the unsatisfiable() short-circuit: an invalid
	// $knn/_distance/legacy clause must error here exactly as it would with a
	// satisfiable filter.
	if err = q.validateSourcesIn(ctx); err != nil {
		qb.Close()
		return
	}

	// Fast path: filter provably matches no documents — return an empty
