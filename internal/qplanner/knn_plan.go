package qplanner

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// knn_plan.go is the cost-based plan selection for $knn queries.
//
// The clause's semantics are "the K nearest documents among those passing the
// residual filter". Two enforcement forms exist:
//
//   - DRIVER (approximate): the ANN index returns ef candidates in distance
//     order, the residual filters them, and the k-cut keeps the first K
//     survivors. Recall degrades as the residual gets more selective — the ef
//     candidates may contain few (or none) of the true filtered neighbours.
//   - PROBE (exact): a bounded access path (fixed pk bounds, a bounded
//     secondary index) enumerates the filter candidates, each one's stored
//     vector is scored directly (same kernel and vector source as the
//     brute-force backend), and the true K nearest survivors are kept.
//
// The probe form is exact — under a selective filter it is both faster AND
// more correct than post-filtering an ANN result, so the cost model prefers
// it whenever the candidate count is small. The k-cut, user sort, and
// pagination stack identically on both forms ("k selects, Sort orders, Limit
// paginates").

type knnCandidate struct {
	name string
	cost float64
	est  float64
	idx  *CBOIndex // nil for driver and pk-ids plans
	kind knnPlanKind
}

type knnPlanKind int

const (
	knnPlanDriver knnPlanKind = iota
	knnPlanProbeIds
	knnPlanProbeSeek
)

// buildKnnPlan enumerates the legal $knn plans, costs them, and builds the
// cheapest. Without a probe form (no DistFromDoc) or without any bounded
// access path it degenerates to the ANN driver plan.
func buildKnnPlan(params *PlanParams) *Plan {
	spec := params.Vector
	totalDocs := float64(params.TotalDocs)
	if totalDocs < 1 {
		totalDocs = 1
	}
	needFilter := params.Filter != nil && !isAllFilter(params.Filter)

	pResidual := calculateSelectivity(params.Filter, params.Indexes, totalDocs, params.FieldBounds)
	idFixed := len(params.IDBounds) > 0 && AllBoundsFixed(params.IDBounds)

	// Per-candidate exact scoring: vector extraction is zero-copy from the
	// already-parsed doc, so the kernel cost scales with the dimension.
	scoreCost := CostVecScoreBase + float64(len(spec.Query))*CostVecScoreDim

	var cands []knnCandidate

	// ---- ANN driver (always legal) -------------------------------------
	{
		ef := float64(spec.Ef)
		if ef < 1 {
			ef = 1
		}
		var searchCost, stream float64
		if spec.BruteDriver {
			// Brute-force scans and scores the whole collection; with a
			// residual it returns every doc ranked (topK=0) and the k-cut
			// consumes candidates until K survivors, without one exactly K.
			searchCost = totalDocs * (CostSeqRead + CostKnnBruteDoc + scoreCost)
			stream = totalDocs
			if !needFilter {
				stream = float64(spec.K)
			}
		} else {
			perCand := spec.SearchCostPerCand
			if perCand <= 0 {
				perCand = CostKnnSearchPerCand
			}
			searchCost = ef * perCand
			stream = ef
		}
		// The k-cut stops consumption after K residual survivors.
		consumed := stream
		if needFilter {
			if need := float64(spec.K) / max(pResidual, 0.0001); need < consumed {
				consumed = need
			}
		} else if float64(spec.K) < consumed {
			consumed = float64(spec.K)
		}
		cands = append(cands, knnCandidate{
			name: "KnnSearch", cost: searchCost + consumed*(CostDocFetch+CostFilter),
			est: min(consumed, float64(spec.K)), kind: knnPlanDriver,
		})
	}

	if spec.DistFromDoc != nil {
		finish := func(e float64) float64 {
			kept := min(e, float64(spec.K))
			return e*(CostDocFetch+CostFilter+scoreCost) + sortCost(kept)
		}
		if idFixed {
			e := float64(len(params.IDBounds))
			cands = append(cands, knnCandidate{
				name: "KnnProbeIds", cost: finish(e), est: min(e, float64(spec.K)),
				kind: knnPlanProbeIds,
			})
		}
		var fieldSelBuf [8]fieldSelEntry
		fieldSel := collectFieldSelectivity(params, totalDocs, fieldSelBuf[:0])
		for i := range params.Indexes {
			idx := &params.Indexes[i]
			if len(idx.Bounds) == 0 {
				continue
			}
			if !sparseIndexComplete(idx, params.Filter) {
				continue
			}
			e := estimateIndexDocsWithFieldSel(idx, totalDocs, fieldSel)
			if e < 1 {
				e = 1
			}
			nSeeks := float64(len(idx.Bounds))
			if nSeeks < 1 {
				nSeeks = 1
			}
			cands = append(cands, knnCandidate{
				name: idx.candidateName("KnnProbeSeek"), idx: idx,
				cost: nSeeks*CostIndexSeek + e*CostSeqRead + finish(e),
				est:  min(e, float64(spec.K)), kind: knnPlanProbeSeek,
			})
		}
	}

	// Hint boosts: the vector index name boosts the driver, the pk field the
	// pk probe, a secondary index name its probe.
	if len(params.IndexHints) > 0 {
		pk := params.PrimaryKey
		if pk == "" {
			pk = "id"
		}
		for ci := range cands {
			c := &cands[ci]
			hintName := spec.IndexName
			switch {
			case c.idx != nil:
				hintName = c.idx.Info.Name
			case c.kind == knnPlanProbeIds:
				hintName = pk
			}
			for _, h := range params.IndexHints {
				if h.IndexName == hintName {
					c.cost -= float64(h.Boost)
				}
			}
		}
	}

	best := &cands[0]
	for ci := 1; ci < len(cands); ci++ {
		c := &cands[ci]
		if c.cost < best.cost {
			best = c
			continue
		}
		// Break an exact tie between two per-index probe candidates on the index
		// name: those are appended in index order, which differs between a live
