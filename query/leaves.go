package query

import (
	"sync"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// leafBuf is the leaf-set scratch Key.Ok borrows when the caller passes no
// DocBuffer.
type leafBuf struct {
	leaves []anyenc.Leaf
}

var leafBufPool = sync.Pool{New: func() any { return &leafBuf{} }}

// LeafFilter evaluates a filter against the LEAF SET of a dotted path — the
// values anyenc.Value.AppendLeaves yields when the path crosses an array of
// objects (a nil Value is a missing leaf). Key.Ok calls it whenever a path
// resolves to more than one leaf; a single leaf goes through Ok (or OkElem)
// unchanged.
//
// MongoDB quantifies per operator: a positive predicate matches when ANY
// leaf satisfies it, a negation ($ne, $nin, $not, $nor) when NO leaf
// satisfies the negated predicate, and sibling operators on one path
// quantify independently — {"a.b":{"$gt":1,"$lt":3}} may pick its two
// witnesses from different elements ($elemMatch binds them). Filters that do
// not implement LeafFilter get the positive rule (okLeaves); the negation
// forms implement it themselves.
type LeafFilter interface {
	OkLeaves(leaves []anyenc.Leaf, docBuf *syncpool.DocBuffer) bool
}

// ElemFilter evaluates a filter against ONE value with no array iteration:
// an array value is compared whole. Used for positional leaves ({"a.0":…}
// on an element that is itself an array) and for the elements of an
// $elemMatch operator form. Filters that do not implement it are evaluated
// by Ok, which is right for every filter whose Ok never iterates arrays.
type ElemFilter interface {
	OkElem(v *anyenc.Value, docBuf *syncpool.DocBuffer) bool
}

// okLeaf evaluates f on one leaf, honouring Positional.
func okLeaf(f Filter, l anyenc.Leaf, docBuf *syncpool.DocBuffer) bool {
	if l.Positional {
		return okElem(f, l.Value, docBuf)
	}
	return f.Ok(l.Value, docBuf)
}

func okElem(f Filter, v *anyenc.Value, docBuf *syncpool.DocBuffer) bool {
	if ef, ok := f.(ElemFilter); ok {
		return ef.OkElem(v, docBuf)
	}
	return f.Ok(v, docBuf)
}

// okLeaves is the positive rule: any leaf satisfies f.
func okLeaves(f Filter, leaves []anyenc.Leaf, docBuf *syncpool.DocBuffer) bool {
	if lf, ok := f.(LeafFilter); ok {
		return lf.OkLeaves(leaves, docBuf)
	}
	for _, l := range leaves {
		if okLeaf(f, l, docBuf) {
			return true
		}
	}
	return false
}

