package aggregate

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// Expr is an aggregation expression evaluated against one document.
//
// Supported: field references ("$a.b.c"), literals ({"$literal": x} or any
// plain value), document/array expressions (objects and arrays whose members
// are themselves expressions, Mongo semantics), and the compute operators in
// exprOpParsers — arithmetic/string ($add, $round, $concat, ...), conditional
// ($cond, $switch, $ifNull), comparison ($eq ... $lte, $cmp) and date
// ($dateAdd, $dateDiff, $dateTrunc, $year, $week). Remaining compute
// operators (string transforms, ...) are additive future work: composite
// Expr implementations dispatched in ParseExpr.
type Expr interface {
	// Eval returns the expression value for doc; nil means "missing".
	// Results may be allocated on a; field refs alias doc (zero-copy),
	// except that implicit array traversal collects doc-aliasing elements
	// into an a-allocated array container. Either way the result is valid
	// only while both doc and a are.
	Eval(a *anyenc.Arena, doc *anyenc.Value) (*anyenc.Value, error)
	fmt.Stringer
}

// FieldRefExpr resolves a pre-split document path ("$a.b.c") with Mongo's
// aggregation field-path semantics, including implicit array traversal; see
// resolveFieldPath.
type FieldRefExpr struct {
	Field string // original spelling without "$", for String()
	Path  []string
}

func (e *FieldRefExpr) Eval(a *anyenc.Arena, doc *anyenc.Value) (*anyenc.Value, error) {
	return resolveFieldPath(a, doc, e.Path), nil
}

// resolveFieldPath resolves path against v with Mongo's aggregation
// field-path semantics (ExpressionFieldPath::evaluatePath): nil means
// missing. A non-numeric segment applied to an array maps the remaining
// path (segment included) over the array's elements and collects the
// non-missing results, in order, into an a-allocated array: non-object
// elements — scalars and nested arrays — are skipped, elements lacking the
// field contribute nothing (no null padding), and the result is an array
// even when nothing collects ([] for an empty array or no element with the
// field — never missing). Collected values that are themselves arrays stay
// nested (no flattening), and traversal applies again at each array met
// deeper in the path. A terminal segment's value is returned as is, so "$a"
// naming an array yields the whole array.
//
// Engine extension over Mongo: a numeric segment indexes an array
// (anyenc.Value.Get semantics — out of range means missing) instead of
// collecting field "0"-style names from object elements.
//
// Recursion only descends into object elements after consuming at least one
// segment, so the depth is bounded by len(path).
func resolveFieldPath(a *anyenc.Arena, v *anyenc.Value, path []string) *anyenc.Value {
	for i, seg := range path {
		if v.Type() != anyenc.TypeArray {
			v = v.Get(seg)
			if v == nil {
				return nil
			}
			continue
		}
		if n, numeric := anyenc.ParseIndexSegment(seg); numeric {
			arr, _ := v.Array()
			if n < 0 || n >= len(arr) {
				return nil
			}
