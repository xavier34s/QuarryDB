package aggregate

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/query"
)

// exprOpParsers is the compute-operator vocabulary as data — same pattern as
// stageParsers: dispatch and rejection cannot drift apart. $literal is not
// here: it is an escape handled inline by ParseExpr, not a compute operator.
// Filled by init: the parsers recurse into ParseExpr, so a composite literal
// would be an initialization cycle.
var exprOpParsers map[string]func(*anyenc.Value) (Expr, error)

func init() {
	exprOpParsers = map[string]func(*anyenc.Value) (Expr, error){
		"$add":         func(v *anyenc.Value) (Expr, error) { return parseArith(OpAdd, v) },
		"$subtract":    func(v *anyenc.Value) (Expr, error) { return parseArith(OpSubtract, v) },
		"$multiply":    func(v *anyenc.Value) (Expr, error) { return parseArith(OpMultiply, v) },
		"$divide":      func(v *anyenc.Value) (Expr, error) { return parseArith(OpDivide, v) },
		"$abs":         parseAbs,
		"$round":       parseRound,
		"$concat":      parseConcat,
		"$replaceOne":  parseReplaceOne,
		"$replaceAll":  parseReplaceAll,
		"$split":       parseSplit,
		"$trim":        func(v *anyenc.Value) (Expr, error) { return parseTrim(TrimBoth, v) },
		"$ltrim":       func(v *anyenc.Value) (Expr, error) { return parseTrim(TrimLeft, v) },
		"$rtrim":       func(v *anyenc.Value) (Expr, error) { return parseTrim(TrimRight, v) },
		"$strLenBytes": func(v *anyenc.Value) (Expr, error) { return parseStrLen(false, v) },
		"$strLenCP":    func(v *anyenc.Value) (Expr, error) { return parseStrLen(true, v) },
		"$size":        parseSize,
		"$cond":        parseCond,
		"$switch":      parseSwitch,
		"$ifNull":      parseIfNull,
		"$eq":          func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpEq, v) },
		"$ne":          func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpNe, v) },
		"$gt":          func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpGt, v) },
		"$gte":         func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpGte, v) },
		"$lt":          func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpLt, v) },
		"$lte":         func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpLte, v) },
		"$cmp":         func(v *anyenc.Value) (Expr, error) { return parseCompare(CmpCmp, v) },
		"$dateAdd":     parseDateAdd,
		"$dateDiff":    parseDateDiff,
		"$dateTrunc":   parseDateTrunc,
		"$year":        func(v *anyenc.Value) (Expr, error) { return parseDatePart(partYear, v) },
		"$week":        func(v *anyenc.Value) (Expr, error) { return parseDatePart(partWeek, v) },
	}
}

// parseOperands parses an operator's operand list. A non-array operand is a
// one-element list (Mongo's single-operand shorthand). Arity is enforced
// here, at parse time; max <= 0 means variadic.
func parseOperands(op string, v *anyenc.Value, min, max int) ([]Expr, error) {
	items := []*anyenc.Value{v}
	fromArray := v.Type() == anyenc.TypeArray
	if fromArray {
		items, _ = v.Array()
	}
	if len(items) < min || (max > 0 && len(items) > max) {
		return nil, arityError(op, min, max, len(items))
	}
	exprs := make([]Expr, len(items))
	for i, item := range items {
		sub, err := ParseExpr(item)
		if err != nil {
			if !fromArray {
				return nil, err // shorthand operand: no list, no index segment
			}
			return nil, atPath(err, strconv.Itoa(i))
		}
		exprs[i] = sub
	}
	return exprs, nil
}

func arityError(op string, min, max, got int) error {
	var want string
	switch {
	case max <= 0 && min == 1:
		want = "at least 1 operand"
	case max <= 0:
		want = fmt.Sprintf("at least %d operands", min)
	case min == max && min == 1:
		want = "exactly 1 operand"
	case min == max:
		want = fmt.Sprintf("exactly %d operands", min)
	default:
		want = fmt.Sprintf("%d to %d operands", min, max)
	}
	return &query.ParseError{
		Op:     op,
		Reason: fmt.Sprintf("%s requires %s, got %d", op, want, got),
	}
}

// opString renders {$op:[args...]} — the canonical operand-list spelling,
// operator key unquoted like the stage spec Strings.
func opString(op string, args []Expr) string {
	var b strings.Builder
	b.WriteByte('{')
	b.WriteString(op)
	b.WriteString(":[")
	for i, arg := range args {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(arg.String())
	}
	b.WriteString("]}")
	return b.String()
}

// parseParamObject fills slots from an object-form operator spec: each key
// parses into its slot, unknown and duplicate keys are structured errors.
// Required-slot checks stay with the caller.
func parseParamObject(op string, v *anyenc.Value, slots map[string]*Expr) error {
	obj, _ := v.Object()
	var perr error
	obj.Visit(func(key []byte, item *anyenc.Value) {
		if perr != nil {
			return
		}
		slot, ok := slots[string(key)]
		if !ok {
			perr = atPath(&query.ParseError{
				Op:     op,
				Reason: "unknown " + op + " parameter: " + string(key),
			}, string(key))
			return
		}
		if *slot != nil {
			perr = atPath(&query.ParseError{
				Op:     op,
				Reason: "duplicate " + op + " parameter: " + string(key),
			}, string(key))
			return
		}
		sub, err := ParseExpr(item)
		if err != nil {
			perr = atPath(err, string(key))
			return
		}
		*slot = sub
	})
	return perr
}

// evalNumber evaluates sub as a numeric operand. ok=false means the operator
// result is null: the operand is missing, null, or non-numeric. Mongo raises
// a runtime error for non-numeric operands; streaming eval has no
// per-document error channel, so null stands in (see docs/aggregation.md).
// Date arithmetic never comes through here: $add/$subtract classify dateTime
// operands themselves (evalAdd/evalSubtract).
func evalNumber(sub Expr, a *anyenc.Arena, doc *anyenc.Value) (f float64, ok bool, err error) {
	v, err := sub.Eval(a, doc)
	if err != nil || v == nil || v.Type() != anyenc.TypeNumber {
		return 0, false, err
	}
	f, _ = v.Float64()
	return f, true, nil
}

// newNumber creates an arena number; a non-finite result (overflow, NaN) maps
// to null — same no-error-channel rationale as evalNumber.
func newNumber(a *anyenc.Arena, f float64) *anyenc.Value {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return a.NewNull()
	}
	return a.NewNumberFloat64(f)
}

// ArithOp identifies an arithmetic expression operator.
type ArithOp uint8

const (
	OpAdd ArithOp = iota
	OpSubtract
	OpMultiply
	OpDivide
)

var arithOpNames = [...]string{"$add", "$subtract", "$multiply", "$divide"}

func (op ArithOp) String() string { return arithOpNames[op] }

// ArithExpr evaluates $add/$subtract/$multiply/$divide over numeric operands,
// plus Mongo's date arithmetic: $add with exactly one dateTime operand shifts
// it by the numeric sum of millis, and $subtract handles [date, date] →
// millis and [date, number] → date. Any other mix, a missing/null/non-numeric
// operand, division by zero, overflow and a non-finite result make the result
// null (Mongo errors for these; see evalNumber). An empty operand list yields
// the operator's identity, Mongo semantics ($add 0, $multiply 1).
type ArithExpr struct {
	Op   ArithOp
	Args []Expr
}

func parseArith(op ArithOp, v *anyenc.Value) (Expr, error) {
	min, max := 0, 0 // $add/$multiply: variadic, empty allowed
	if op == OpSubtract || op == OpDivide {
		min, max = 2, 2
	}
	args, err := parseOperands(op.String(), v, min, max)
	if err != nil {
		return nil, err
	}
	return &ArithExpr{Op: op, Args: args}, nil
}

func (e *ArithExpr) Eval(a *anyenc.Arena, doc *anyenc.Value) (*anyenc.Value, error) {
	switch {
	case len(e.Args) == 0:
		if e.Op == OpMultiply {
			return a.NewNumberFloat64(1), nil
		}
		return a.NewNumberFloat64(0), nil // $add
	case e.Op == OpAdd:
		return e.evalAdd(a, doc)
	case e.Op == OpSubtract:
		return e.evalSubtract(a, doc)
	}
	// $multiply/$divide: numeric operands only. The first operand seeds the
	// accumulator, so one loop serves both the variadic and binary forms.
	var acc float64
	for i, arg := range e.Args {
		f, ok, err := evalNumber(arg, a, doc)
		if err != nil {
			return nil, err
		}
		if !ok {
			return a.NewNull(), nil
		}
		if i == 0 {
			acc = f
			continue
		}
		if e.Op == OpDivide {
			if f == 0 {
				return a.NewNull(), nil
			}
			acc /= f
		} else {
			acc *= f
		}
	}
	return newNumber(a, acc), nil
}

// evalAdd sums numeric operands; at most one dateTime operand shifts by that
// sum of millis (fraction truncated). Two dateTimes, any other non-numeric
// operand and overflow → null.
func (e *ArithExpr) evalAdd(a *anyenc.Arena, doc *anyenc.Value) (*anyenc.Value, error) {
	var (
		acc    float64
		dateMs int64
		dates  int
	)
	for _, arg := range e.Args {
		v, err := arg.Eval(a, doc)
		if err != nil {
			return nil, err
		}
		if v != nil && v.Type() == anyenc.TypeDateTime {
			if dates++; dates > 1 {
				return a.NewNull(), nil
			}
			dateMs, _ = v.DateTimeMillis()
			continue
		}
		if v == nil || v.Type() != anyenc.TypeNumber {
			return a.NewNull(), nil
		}
		f, _ := v.Float64()
		acc += f
	}
	if dates == 0 {
