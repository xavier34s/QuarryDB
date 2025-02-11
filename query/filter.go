package query

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/valyala/fastjson"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
	"unsafe"
)

// Filter is built once (ParseCondition or a constructor) and is immutable
// afterwards: it may be shared by any number of queries running concurrently.
// Ok and IndexBounds never mutate filter state and need no synchronization;
// bound bytes returned by IndexBounds that alias filter memory are clipped to
// cap == len so downstream appends reallocate instead of writing into the
// shared filter. Pinned by TestFilterConcurrentReuse and
// TestIndexBounds_FilterOwnedBytesAreCapped; see docs/query-filter-contract.md.
type Filter interface {
	// Ok evaluates whether the given value satisfies the filter condition.
	// docBuf is optional and can be nil, it's used to reuse memory between
	// calls: with a warm per-query DocBuffer, Ok is alloc-free
	// (TestFilterOkAllocFree).
	Ok(v *anyenc.Value, docBuf *syncpool.DocBuffer) bool

	// IndexBounds appends bounds to the bs for the given field if it is applicable
	IndexBounds(fieldName string, bs Bounds) (bounds Bounds)

	fmt.Stringer
}

type CompOp uint8

var orExpressionLimit = 10000

const (
	CompOpEq CompOp = iota
	CompOpGt
	CompOpGte
	CompOpLt
	CompOpLte
	CompOpNe
)

func NewComp(op CompOp, value any) *Comp {
	return &Comp{
		EqValue: anyenc.AppendAnyValue(nil, value),
		CompOp:  op,
	}
}

func NewCompValue(op CompOp, value *anyenc.Value) *Comp {
	return &Comp{
		EqValue: value.MarshalTo(nil),
		CompOp:  op,
	}
}

type Comp struct {
	EqValue  []byte
	CompOp   CompOp
	notArray bool
}

var valueNull = anyenc.MustParseJson("null")

var encodedNull = []byte{byte(anyenc.TypeNull)}

// isOrderingOp reports whether the op places its operands on the scalar order.
// $eq/$ne do not: they are byte equality, which is well-defined for a vector.
func (e *Comp) isOrderingOp() bool {
	switch e.CompOp {
	case CompOpGt, CompOpGte, CompOpLt, CompOpLte:
		return true
	}
	return false
}

// eqIsVector reports whether the filter operand is a packed TypeVectorF32 value.
func (e *Comp) eqIsVector() bool {
	return len(e.EqValue) > 0 && e.EqValue[0] == byte(anyenc.TypeVectorF32)
}

// bracket maps a type tag to its comparison bracket. Ordering ops compare only
// inside a bracket (MongoDB type bracketing: a probe of another type is never
// less or greater, it is simply not matched). The bracket is the anyenc type
// tag, except that false and true share one — Mongo has a single bool type, so
// {"$gt":false} matches true. Numbers already share TypeNumber. A missing field
// probes as null, so it is in no non-null bracket: {"$lt":5} never matches an
// absent field, {"$gte":null} matches null and missing, {"$gt":null} nothing.
// Sort keeps the full tag order, exactly as Mongo's sort keeps full BSON order.
func bracket(tag byte) byte {
	if tag == byte(anyenc.TypeTrue) {
		return byte(anyenc.TypeFalse)
	}
	return tag
}

// bracketHi returns the first tag ABOVE the bracket holding tag: the exclusive
// upper edge of the bracket's key range.
func bracketHi(tag byte) byte {
	if tag == byte(anyenc.TypeFalse) {
		return byte(anyenc.TypeTrue) + 1
	}
	return tag + 1
}

// tagBound holds the single-byte bracket edges IndexBounds clamps ordering ops
// with. Read-only and cap == len, so planner bound extension reallocates
// (docs/query-filter-contract.md item 3).
var tagBound = func() (t [256][]byte) {
	all := make([]byte, 256)
	for i := range t {
		all[i] = byte(i)
		t[i] = all[i : i+1 : i+1]
	}
	return t
}()

// sameBracket reports whether the operand and an encoded probe share a
// bracket. False for a degenerate (empty) operand or probe.
func (e *Comp) sameBracket(b []byte) bool {
	return len(e.EqValue) > 0 && len(b) > 0 && bracket(e.EqValue[0]) == bracket(b[0])
}

// tagMismatch resolves a scalar probe whose type tag differs from the
// operand's. Equality is decided by the tag alone; an ordering op is false
// across brackets and falls back to tag order inside one (only false/true —
// their tags ARE the value order).
func (e *Comp) tagMismatch(tag byte) bool {
	switch e.CompOp {
	case CompOpEq:
		return false
	case CompOpNe:
		return true
	}
	if bracket(e.EqValue[0]) != bracket(tag) {
		return false
	}
	return e.compResult(compareBytes(e.EqValue[0], tag))
}

// Rule V: a vector is not a point on the scalar order.
//
// Bracketing already makes an ordering op against a vector false (a vector is
// its own bracket). These guards predate it and stay as defense in depth: before
// them, TypeVectorF32 (10) sorting above every scalar tag made {"v":{"$gt":1}}
// on a vector field — and {"anyField":{"$lt":{"$vector":[..]}}} on any field,
// even an absent one — true for EVERY document, which on Query.Delete emptied
// the collection with err=nil. $eq/$ne are unaffected: byte equality is
// well-defined for a vector.
//
// The parser rejects the operand-side spelling outright (ErrVectorNotOrderable);
// these guards are what protect hand-built filters, which never see the parser.
func (e *Comp) Ok(v *anyenc.Value, docBuf *syncpool.DocBuffer) bool {
	// Operand side. Must precede both the nil check and the array branch below:
	// e.comp(encodedNull) would make $lt true for an ABSENT field (null's tag 1 <
	// vector's tag 10), and the whole-array shortcut (notArray is false on a
	// hand-built Comp) would make it true for an array-valued one.
	if e.isOrderingOp() && e.eqIsVector() {
		return false
	}
	if v == nil {
		return e.comp(encodedNull)
	}

	if v.Type() == anyenc.TypeArray {
		vals, _ := v.Array()
		if e.CompOp == CompOpNe {
			if !e.notArray {
				if docBuf == nil {
					docBuf = &syncpool.DocBuffer{}
				}
				docBuf.SmallBuf = v.MarshalTo(docBuf.SmallBuf[:0])
				if !e.comp(docBuf.SmallBuf) {
					return false
				}
			}
			for _, val := range vals {
				if !e.okScalar(val, docBuf) {
					return false
				}
			}

			return true
		} else {
			if !e.notArray {
				if docBuf == nil {
					docBuf = &syncpool.DocBuffer{}
				}
				docBuf.SmallBuf = v.MarshalTo(docBuf.SmallBuf[:0])
				if e.comp(docBuf.SmallBuf) {
					return true
				}
			}
			for _, val := range vals {
				if e.okScalar(val, docBuf) {
					return true
				}
			}
			return false
		}
	}
	return e.okScalar(v, docBuf)
}

// okScalar compares one non-array value against EqValue, equivalent to
// e.comp(v.MarshalTo(...)) but skipping the marshal whenever the comparison is
// decidable from the value alone: the encoding starts with the type tag, so
// mismatched tags resolve on the first byte (tagMismatch); same-type numbers compare as the
// monotonic uint64 the encoding is built from (see encodeFloatBits);
// null/true/false encode as the bare tag. Strings, binary, and nested
// containers fall back to marshal + bytes.Compare.
func (e *Comp) okScalar(v *anyenc.Value, docBuf *syncpool.DocBuffer) bool {
	// Rule V, probe side: the stored value is the vector, as in
	// {"v":{"$gt":1}}. See Comp.Ok for the rationale. Reached for a top-level
	// value and for each element of an array — a vector nested deeper (inside an
	// object, or inside an array compared whole) still resolves on the tag, the
	// same as any other higher-tag value in a container.
	//
	// The eqIsVector disjunct is defense-in-depth: every production caller enters
	// through Comp.Ok, which already rejected the operand side. Keep it — okScalar
	// is unexported and must not become true for a vector if a new caller appears.
	if e.isOrderingOp() && (v.Type() == anyenc.TypeVectorF32 || e.eqIsVector()) {
		return false
	}
	if len(e.EqValue) > 0 {
		switch t := v.Type(); t {
		case anyenc.TypeArray, anyenc.TypeObject:
			// containers need their full encoding — no tag short-circuit:
			// e.g. an array EqValue and an array probe share the tag byte
		case anyenc.TypeNumber:
			if tag := byte(t); e.EqValue[0] != tag {
				return e.tagMismatch(tag)
			}
			if len(e.EqValue) == 1+8 {
				f, _ := v.Float64()
				return e.compResult(compareUint64(
					binary.BigEndian.Uint64(e.EqValue[1:]),
					encodeFloatBits(f),
				))
			}
		case anyenc.TypeNull, anyenc.TypeTrue, anyenc.TypeFalse:
			if tag := byte(t); e.EqValue[0] != tag {
				return e.tagMismatch(tag)
			}
			// single-byte encoding: equal unless EqValue carries extra bytes
			if len(e.EqValue) == 1 {
				return e.compResult(0)
			}
			return e.compResult(1)
		case anyenc.TypeString:
			if tag := byte(t); e.EqValue[0] != tag {
				return e.tagMismatch(tag)
			}
			// Plain (NUL-free) probe strings encode as tag + raw bytes + EOS
			// (0x00 inside a string is escaped as the pair (0x00, 0xFF)), so
			// the comparison can run on raw bytes without marshaling.
			sb, _ := v.StringBytes()
			if bytes.IndexByte(sb, 0) < 0 {
				n := len(e.EqValue)
				if e.CompOp == CompOpEq || e.CompOp == CompOpNe {
					// only equality matters: EqValue must be byte-identical to
					// tag + sb + EOS (any malformed EqValue is simply unequal)
					if n == len(sb)+2 && e.EqValue[n-1] == 0 && bytes.Equal(e.EqValue[1:n-1], sb) {
						return e.compResult(0)
					}
					return e.compResult(1)
				}
				// ordering ops additionally need the EqValue payload to be a
				// plain string (an interior 0x00 means an escape pair or
				// trailing junk): then both payloads are raw strings and the
				// shared EOS terminator preserves order.
				if n >= 2 && e.EqValue[n-1] == 0 {
					payload := e.EqValue[1 : n-1]
					if bytes.IndexByte(payload, 0) < 0 {
						return e.compResult(bytes.Compare(payload, sb))
					}
				}
			}
		default:
			// binary/vector/objectId/dateTime: a differing tag decides
			if tag := byte(t); e.EqValue[0] != tag {
				return e.tagMismatch(tag)
			}
		}
	}
	if docBuf == nil {
		docBuf = &syncpool.DocBuffer{}
	}
	docBuf.SmallBuf = v.MarshalTo(docBuf.SmallBuf[:0])
	return e.comp(docBuf.SmallBuf)
}

// encodeFloatBits returns the uint64 whose big-endian bytes are exactly
// anyenc.AppendFloat64's encoding of f (sign-flip scheme, -0 normalized to +0),
// so uint64 order == encoded byte order.
func encodeFloatBits(f float64) uint64 {
	bits := math.Float64bits(f)
	if bits&(1<<63) != 0 {
		if bits == 1<<63 { // -0 normalizes to +0's encoding
			return bits
		}
		return ^bits
	}
	return bits | 1<<63
}

func compareBytes(a, b byte) int {
	if a < b {
		return -1
	} else if a > b {
		return 1
	}
	return 0
}

func compareUint64(a, b uint64) int {
	if a < b {
		return -1
	} else if a > b {
		return 1
	}
	return 0
}

// IndexBounds emits the EXACT key image of the predicate: an ordering op's
// range is clamped to the operand's bracket ($gt X is (X, hi), $lt X is [lo,
// X)), so the bounds admit exactly the keys Ok accepts. Exactness is load-
// bearing — the planner elides the residual filter where a single predicate's
// bounds cover it (indexScanCoversFilter) — and it is what keeps a wrong-typed
// literal from walking a whole index: a number-tagged $gte on a dateTime index
// is an empty range, not a full scan, and interpolation prices it as such.
// Degenerate shapes contribute no bounds rather than an unsatisfiable one: an
// empty operand, and a half-open range that is empty because the operand IS
// its bracket's lower edge ({"$lt":null}, {"$lt":false}) — Start == End would
// read as a fixed point.
func (e *Comp) IndexBounds(fieldName string, bs Bounds) (bounds Bounds) {
	// Clip spare capacity: a built Comp is shared by concurrent queries, and
	// the planner extends bound bytes with appends (AdjustBoundsForNonUnique,
	// padReverseBounds). cap == len forces those appends to reallocate instead
	// of writing into EqValue's backing array shared across queries (In gives
	// the same guarantee via inBoundBytes).
	ev := e.EqValue[:len(e.EqValue):len(e.EqValue)]
	if e.isOrderingOp() && (len(ev) == 0 || e.eqIsVector() || bracketHi(ev[0]) == 0) {
		// Nothing to seek: a degenerate operand, an ordering op against a
		// vector (Rule V — Ok is false, and a vector-tag range would let a
		// residual-elided scan return rows), or a corrupt tag with no bracket.
		return bs
	}
	switch e.CompOp {
	case CompOpEq:
		return bs.Append(Bound{
			Start:        ev,
			End:          ev,
			StartInclude: true,
			EndInclude:   true,
		})
	case CompOpGt:
		return bs.Append(Bound{
			Start:   ev,
			End:     tagBound[bracketHi(ev[0])],
			endEdge: true,
		})
	case CompOpGte:
		return bs.Append(Bound{
			Start:        ev,
			StartInclude: true,
			End:          tagBound[bracketHi(ev[0])],
			endEdge:      true,
		})
	case CompOpLt:
		lo := tagBound[bracket(ev[0])]
		if bytes.Equal(lo, ev) {
			return bs // [lo, lo): nothing below the bracket's first value
		}
		return bs.Append(Bound{
			Start:        lo,
			StartInclude: true,
			End:          ev,
			startEdge:    true,
		})
	case CompOpLte:
