package aggregate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/query"
)

// Prefix is the leading pipeline part that can be pushed down into the access
// plan (the regular Find machinery: index/CBO selection, FTS/vector sources,
// index-order sorts, cursor-level offset skips).
type Prefix struct {
	Filter query.Filter // folded leading $match chain; nil if none
	Sort   query.Sort   // nil if no $sort was pushed
	Skip   int
	Limit  int // 0 = none
}

// SplitPrefix consumes the longest pushable pipeline prefix in canonical
// order — $match* → $sort? → $skip? → $limit? — and returns it together with
// the remaining stages (which run as in-pipeline operators). Pushdown stops
// at the first stage that synthesizes documents ($group/$project/$addFields/
// $unwind/$count) and at any stage out of canonical order: a $match after
// $skip/$limit does not commute, and out-of-order combinations are rare
// enough that running them in-pipeline (correct, just unoptimized) beats
// rewrite complexity.
//
// $expr predicates are never pushed into the access plan: a leading $match's
// ordinary filter part enters the prefix (index-eligible) while its
// expressions come back as a synthesized residual MatchSpec at the head of
// the remaining stages. A following $sort may still be pushed — filtering a
// sorted stream preserves its order — but $skip/$limit may not: they would
// truncate before the residual predicate runs.
func SplitPrefix(p Pipeline) (Prefix, Pipeline) {
	var (
		pre     Prefix
		filters []query.Filter
		exprs   []Expr
		phase   int // 0: $match, 1: $sort, 2: $skip, 3: $limit
		i       int
	)
loop:
	for ; i < len(p); i++ {
		switch sp := p[i].(type) {
		case MatchSpec:
			if phase > 0 {
				break loop
			}
			if sp.Filter != nil {
				filters = append(filters, sp.Filter)
			}
			exprs = append(exprs, sp.Exprs...)
		case SortSpec:
			if phase >= 1 {
				break loop
			}
			pre.Sort = sp.Sort
			phase = 1
		case SkipSpec:
			if phase >= 2 || len(exprs) > 0 {
				break loop
			}
			pre.Skip = sp.N
			phase = 2
		case LimitSpec:
			if phase >= 3 || len(exprs) > 0 {
				break loop
			}
			pre.Limit = sp.N
			phase = 3
		default:
			break loop
		}
	}
	switch len(filters) {
	case 0:
	case 1:
		pre.Filter = filters[0]
	default:
		pre.Filter = query.And(filters)
	}
	rest := p[i:]
	if len(exprs) > 0 {
		rest = append(Pipeline{MatchSpec{Exprs: exprs}}, rest...)
	}
