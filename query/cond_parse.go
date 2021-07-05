package query

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/parser"
)

// ErrVectorNotOrderable is returned when an ordering operator ($gt/$gte/$lt/$lte)
// is given a vector operand. Vectors are not points on the scalar order (Rule
// V): the anyenc tag order sorts every vector above every scalar, which made
// such a comparison true for every document — emptying the collection on Delete.
// Equality ($eq/$ne) against a vector remains legal: it is byte equality.
var ErrVectorNotOrderable = errors.New("quarrydb: a vector is not orderable")

type Operator uint8

const (
	opAnd Operator = iota
	opOr
	opNor
	opText

	_opVal
	opNe
	opEq
	opGt
	opGte
	opLt
	opLte

	opIn
	opNin
	opAll
	opNot
	opExists
	opType
	opRegexp
	opSize

	// opKnn is appended at the END of the block deliberately: it stays > _opVal
	// (field-level for free via isTopLevel) and shifts no existing iota value.
	opKnn

	// opOptions is not a predicate: it is the Mongo-style modifier of a sibling
	// $regex ({f: {"$regex": "...", "$options": "i"}}). It is in the vocabulary
	// so the token is recognized (and advertised by Operators()), but it is
	// consumed by parseCompObjOp's visitor and compiled into the sibling
	// Regexp, never by makeCompFilter. Appended at the end for the same
	// iota-stability reason as opKnn.
	opOptions

	// opElemMatch: {"$elemMatch": …}, field-level (> _opVal); appended for the
	// same iota-stability reason.
	opElemMatch
)

var opBytesPrefix = []byte("$")

func MustParseCondition(cond any) Filter {
	f, err := ParseCondition(cond)
	if err != nil {
		panic(err)
	}
	return f
}

func ParseCondition(cond any) (Filter, error) {
	if cond == nil {
		return All{}, nil
	}
	if f, ok := cond.(Filter); ok {
		return f, nil
	}

	v, err := parser.Parse(cond)
	if err != nil {
		return nil, err
	}
	return parseAnd(v)
}

func parseAndArray(v *anyenc.Value) (f Filter, err error) {
	if v.Type() != anyenc.TypeArray {
		return nil, &ParseError{Op: "$and", Reason: "$and must be an array"}
	}
	arr, _ := v.Array()
	var fs And
	if len(arr) > 1 {
		fs = make(And, 0, len(arr))
	}
	for i, el := range arr {
		if f, err = parseAnd(el); err != nil {
			return nil, atPath(err, strconv.Itoa(i))
		}
		if fs != nil {
			fs = append(fs, f)
		}
	}
	if fs != nil {
		return &fs, nil
	}
	return
}

func parseOrArray(v *anyenc.Value) (f Filter, err error) {
	if v.Type() != anyenc.TypeArray {
		return nil, &ParseError{Op: "$or", Reason: "$or must be an array"}
	}
	arr, _ := v.Array()
	var fs Or
	if len(arr) > 1 {
		fs = make(Or, 0, len(arr))
	}
	for i, el := range arr {
		if f, err = parseAnd(el); err != nil {
			return nil, atPath(err, strconv.Itoa(i))
		}
		if fs != nil {
			fs = append(fs, f)
		}
	}
	if fs != nil {
		return fs, nil
	}
	return
}

func parseNorArray(v *anyenc.Value) (f Filter, err error) {
	if v.Type() != anyenc.TypeArray {
		return nil, &ParseError{Op: "$nor", Reason: "$nor must be an array"}
	}
	arr, _ := v.Array()
	fs := make(Nor, 0, len(arr))
	for i, el := range arr {
		if f, err = parseAnd(el); err != nil {
			return nil, atPath(err, strconv.Itoa(i))
		}
		fs = append(fs, f)
	}
	return fs, nil
}

func parseAnd(val *anyenc.Value) (res Filter, err error) {
	if val.Type() != anyenc.TypeObject {
		return nil, &ParseError{Reason: "query filter must be an object"}
	}
	obj, _ := val.Object()
	var fs And
	var f Filter
	if obj.Len() > 1 {
		fs = make(And, 0, obj.Len())
	}
	var (
		isOp bool
		op   Operator
	)
	obj.Visit(func(key []byte, v *anyenc.Value) {
		if err != nil {
			return
		}
		isOp, op, err = isOperator(key)
		if err != nil {
			err = atPath(err, string(key))
			return
		}
		if isOp {
			if !isTopLevel(op) {
				// isOperator has already recognized the key, so this fires for
				// a KNOWN operator in a position that does not accept it (e.g.
				// {"$eq": 1}) — a distinct fault from an unrecognized token,
				// deliberately not wrapping ErrUnknownOperator.
				err = atPath(&ParseError{
					Op:     string(key),
					Reason: "operator " + string(key) + " is not valid at the top level",
				}, string(key))
				return
			}

			switch op {
			case opAnd:
