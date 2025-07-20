package query

import (
	"fmt"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// ElemMatch is {"$elemMatch": …}: the value must be an array with at least
// one element satisfying Cond as a whole — the one way to bind several
// predicates to the SAME element, where {"a.b":{"$gt":1,"$lt":3}} may pick
// two different ones.
//
// Two forms, decided by the operand's first key (MongoDB's rule):
//   - object form — {"$elemMatch": {"b": 1, "c": {"$gt": 2}}}, also
//     {"$or": …} / {} — Cond is a document condition applied to each
//     OBJECT element. Engine divergence: Mongo also admits array elements,
//     matched as objects keyed by position ("0", "1", …); here they never
//     match, so a path inside Cond cannot silently traverse a nested array.
//   - value form — {"$elemMatch": {"$gt": 1, "$lt": 3}} — Cond is an
//     operator set applied to each element as ONE value (ElemFilter): an
//     element that is itself an array is compared whole, exactly as a
//     positional leaf is.
//
// $text and $knn are rejected inside either form at parse time.
type ElemMatch struct {
	Cond      Filter
	ValueForm bool
}

func (e ElemMatch) Ok(v *anyenc.Value, buf *syncpool.DocBuffer) bool {
	if v == nil || v.Type() != anyenc.TypeArray {
		return false
	}
	arr, _ := v.Array()
	for _, el := range arr {
		if e.ValueForm {
			if okElem(e.Cond, el, buf) {
				return true
			}
		} else if el.Type() == anyenc.TypeObject && e.Cond.Ok(el, buf) {
			return true
		}
	}
	return false
}

// IndexBounds for the value form are Cond's bounds on the field: a matching
// element's value is one of the field's fan-out entries, so element-level
// bounds are a sound superset. Cond's operators all hold for that SAME
// element, so their bounds are intersected (TightIndexBounds): the
// intersection is a sound seek range even on a multikey index, unlike the
// first-conjunct superset And.IndexBounds must settle for at field level,
// where each conjunct may be satisfied by a different element. Nothing is
// contributed when the field is a positional path, whose leaf is stored
// whole (no element entries), when Cond nests another $elemMatch, which
// looks inside an element the index stores whole, or when the intersection
// is provably empty (no element can satisfy Cond; the residual rejects every
// row). The object form contributes nothing on its own field;
// Key.IndexBounds re-keys its Cond under the sub-fields (elemMatchSubField).
func (e ElemMatch) IndexBounds(fieldName string, bs Bounds) (bounds Bounds) {
	if !e.ValueForm || lastSegmentNumeric(fieldName) || ContainsElemMatch(e.Cond) {
		return bs
	}
	tight, empty := TightIndexBounds(e.Cond, fieldName)
	if empty {
		return bs
	}
	for _, b := range tight {
		bs = bs.Append(b)
	}
	return bs
}

// ElemMatchSubField resolves fieldName, a path below this key's, to the
