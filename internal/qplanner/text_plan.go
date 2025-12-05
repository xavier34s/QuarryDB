package qplanner

import (
	"fmt"
	"slices"
)

// text_plan.go is the cost-based plan selection for $text queries. The $text
// predicate can be enforced two ways:
//
//   - DRIVER: FtsIter walks the posting lists and streams candidates in
//     relevance order; everything else is a residual filter. Cost is O(Σ df) —
//     the length of the involved posting lists — regardless of how selective
//     the rest of the query is.
//   - PROBE: another access path (fixed primary-key bounds, a bounded or
//     sort-covering secondary index, or a sparse index whose fields the
//     residual guarantees) enumerates candidates and each one is
//     verified against the text index individually (FtsProbeIter). Cost scales
//     with the candidate count, not the posting lists.
//
// The two forms select exactly the same documents (the prober is
// score-bit-identical to the driver by contract), so choosing between them is
// a pure cost decision fed by exact per-term document frequencies
// (FtsPlanStats) and the same sketch/interpolation estimates the ordinary CBO
// uses. No shape rules: a query where the restriction is broad prices the
// probe form out naturally.
//
// Ordering: when the query wants relevance order (no real-field sort) and the
// order is observable (Iter, or a bounded write selecting rows by it), a probe
// plan runs the FtsProbeIter in rank mode, reproducing the driver's exact
// (score desc, IntDocID asc) order — bounded writes then modify identical rows
// under either plan. When order is irrelevant (Count, unbounded writes) or an
// explicit sort reorders anyway, the probe streams.

// textCandidate is one enumerated $text plan alternative.
type textCandidate struct {
	name    string
	cost    float64
	estRows float64
	idx     *CBOIndex // nil for driver and pk-ids plans
	kind    textPlanKind
}

type textPlanKind int

const (
	textPlanDriver textPlanKind = iota
	textPlanProbeIds
	textPlanProbeSeek
	textPlanProbeScan
)

// buildTextPlan enumerates the legal $text plans, costs them, and builds the
// cheapest. With no usable probe form (no Probe func, no stats, no candidate
// access paths) it degenerates to the driver plan — the pre-CBO behavior.
func buildTextPlan(params *PlanParams) *Plan {
	spec := params.Fts
	totalDocs := float64(params.TotalDocs)
	if spec.Stats.CorpusDocs > totalDocs {
		totalDocs = spec.Stats.CorpusDocs
	}
	if totalDocs < 1 {
		totalDocs = 1
	}
	needSort := params.Sorter != nil
	needFilter := params.Filter != nil && !isAllFilter(params.Filter)

	canProbe := spec.Probe != nil && spec.Stats.Valid
	stats := spec.Stats

	// selText: fraction of the collection matching the $text predicate.
	selText := stats.EstMatches / totalDocs
	if selText <= 0 {
		selText = 0.0001
	}
	if selText > 1 {
		selText = 1
	}

	// pResidual: combined selectivity of the residual (non-text) predicates,
	// from the same estimator the ordinary CBO uses.
	pResidual := calculateSelectivity(params.Filter, params.Indexes, totalDocs, params.FieldBounds)

	// Fixed primary-key bounds bound both the driver's gate and the pk probe.
	idFixed := len(params.IDBounds) > 0 && AllBoundsFixed(params.IDBounds)

	// idScope: fraction of the collection the pk bounds admit (1 when
	// unbounded or non-fixed — the gate still applies at runtime, but the
	// cost model has no estimate for a pk range here).
	idScope := 1.0
	if idFixed {
		idScope = float64(len(params.IDBounds)) / totalDocs
		if idScope > 1 {
			idScope = 1
		}
	}
	// pOther: residual selectivity excluding the pk restriction (candidates
	// that already satisfy the pk bounds still face the rest of the residual).
	pOther := pResidual
	if idScope > 0 && idScope < 1 {
		pOther = pResidual / idScope
	}
	if pOther > 1 {
		pOther = 1
	}
	if pOther <= 0 {
		pOther = 0.0001
	}

	limitN := float64(params.Limit + params.Offset)

	// Rank mode: relevance order must be reproduced by a probe plan — the
	// order is observable (public iterator, or a bounded write selecting rows
	// by it). Count and unbounded writes are set-invariant and stream.
	rankMode := params.Sorter == nil && !params.CountOnly &&
		(params.Limit > 0 || params.Offset > 0 || spec.NeedScores)

	probeDocCost := CostFtsProbeDoc + stats.ProbeTerms*CostFtsProbeTerm

	var cands []textCandidate

	// ---- Driver plan (always legal) ------------------------------------
	{
		accCost := stats.SumDF * CostFtsPosting
