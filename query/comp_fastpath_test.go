package query

import (
	"bytes"
	"math"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// refBracket is the oracle's own copy of the bracket rule (MongoDB type
// bracketing): the type tag, with false/true folded into one bracket.
func refBracket(tag byte) byte {
	if tag == byte(anyenc.TypeTrue) {
		return byte(anyenc.TypeFalse)
	}
	return tag
}

// refComp is the pre-fast-path comparison: bytes.Compare of the marshaled
// operands, with ordering ops restricted to one bracket — a probe outside the
// operand's bracket (or a degenerate empty side) is never less or greater.
// Rule V is the one divergence from pure bracketing: a vector is not
// orderable even against itself (docs/query-filter-contract.md item 6).
func refComp(e *Comp, probe []byte) bool {
	switch e.CompOp {
	case CompOpGt, CompOpGte, CompOpLt, CompOpLte:
		if len(e.EqValue) == 0 || len(probe) == 0 || refBracket(e.EqValue[0]) != refBracket(probe[0]) {
			return false
		}
		if e.EqValue[0] == byte(anyenc.TypeVectorF32) {
			return false
		}
	}
	return e.compResult(bytes.Compare(e.EqValue, probe))
}

// compReference marshals the probe and compares it with refComp. okScalar must
// agree with it bit-for-bit for every operator and every value pairing.
//
// The vector values stay in the matrix below so Rule V stays pinned — a vector
// is its own bracket, so an ordering op against one is false on either side.
func compReference(e *Comp, v *anyenc.Value, buf *syncpool.DocBuffer) bool {
	buf.SmallBuf = v.MarshalTo(buf.SmallBuf[:0])
	return refComp(e, buf.SmallBuf)
}

func TestCompOkScalar_MatchesMarshalReference(t *testing.T) {
	a := &anyenc.Arena{}
	values := []*anyenc.Value{
		a.NewNumberFloat64(0),
		a.NewNumberFloat64(math.Copysign(0, -1)), // -0
		a.NewNumberFloat64(1),
		a.NewNumberFloat64(-1),
		a.NewNumberFloat64(1.5),
		a.NewNumberFloat64(-1.5),
		a.NewNumberFloat64(math.MaxFloat64),
		a.NewNumberFloat64(-math.MaxFloat64),
		a.NewNumberFloat64(math.SmallestNonzeroFloat64),
		a.NewNumberFloat64(math.Inf(1)),
		a.NewNumberFloat64(math.Inf(-1)),
		a.NewNumberFloat64(math.NaN()),
		a.NewString(""),
		a.NewString("a"),
		a.NewString("ab"),
		a.NewString("b"),
		a.NewString("\x00"),
		a.NewString("a\x00b"),
		a.NewTrue(),
		a.NewFalse(),
		a.NewNull(),
		a.NewBinary([]byte{0, 1, 2}),
		a.NewVectorF32([]float32{1, 2}),
		a.NewObjectID(anyenc.ObjectID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}),
		a.NewObjectID(anyenc.ObjectID{0xff, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}),
		a.NewDateTimeMillis(0),
		a.NewDateTimeMillis(1756058400000),
		a.NewDateTimeMillis(-1),
		anyenc.MustParseJson(`{"x":1}`),
		anyenc.MustParseJson(`[1,2]`),
	}
	ops := []CompOp{CompOpEq, CompOpNe, CompOpGt, CompOpGte, CompOpLt, CompOpLte}
	buf := &syncpool.DocBuffer{}
	refBuf := &syncpool.DocBuffer{}
	for _, eqV := range values {
		for _, op := range ops {
			cmp := &Comp{CompOp: op, EqValue: eqV.MarshalTo(nil)}
			for _, probe := range values {
				want := compReference(cmp, probe, refBuf)
				if got := cmp.okScalar(probe, buf); got != want {
					t.Errorf("op=%d eq=%s probe=%s: okScalar=%v, reference=%v", op, eqV, probe, got, want)
				}
			}
			// nil probe (absent field) must equal comparing against encoded null:
			// null is its own bracket, so an ordering op with any non-null operand
			// is false for an absent field, and {"$gte":null}/{"$lte":null} match it.
			wantNil := refComp(cmp, valueNull.MarshalTo(nil))
			if got := cmp.Ok(nil, buf); got != wantNil {
				t.Errorf("op=%d eq=%s probe=nil: Ok=%v, reference=%v", op, eqV, got, wantNil)
