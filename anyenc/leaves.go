package anyenc

import "math"

// Leaf is one value a dotted path resolves to (see Value.AppendLeaves).
type Leaf struct {
	// Value is the resolved value; nil is a missing leaf.
	Value *Value
	// Positional is set when the last path segment is numeric and picked
	// this leaf out of an array by position. MongoDB compares such a leaf
	// whole: {"a.0":1} does not look inside a first element [1,2], while
	// {"a.b":1} does look inside a leaf array under b. Consumers honour it
	// the same way (filters skip element iteration, index keys and sort keys
	// take the whole value).
	Positional bool
}

// AppendLeaves appends to dst every value the dotted path resolves to under
// MongoDB's query-matcher field-path semantics and returns the extended
// slice. dst is reused across calls, so the walk allocates nothing once its
// capacity is warm.
//
// Resolution per path segment:
//   - object: descend by key; an absent key is a missing leaf.
//   - array, numeric segment: the element at that index; out of range is a
//     missing leaf. Engine extension over Mongo, which also treats the numeral
//     as a key of object elements.
//   - array, other segment: the remaining path (this segment included) is
//     mapped over the elements. An object element continues the walk; an
//     element that cannot carry the path (scalar, null, nested array) is a
//     missing leaf; an empty array is one missing leaf.
//   - scalar or null met before the last segment: a missing leaf.
//
// A leaf that is itself an array is appended whole — the caller decides
// whether to look inside it (filters do, per element, unless the leaf is
// Positional; sorts take the extremum). With no array on the path the result
// is exactly one entry, equal to Get(path...).
//
// Missing leaves are deliberate: they carry the "no value here" fact that
// the null-equality family, $exists and sort keys all need, and keep every
// consumer (filter, sort, index key) on one definition. Mongo's matcher
// skips non-object elements instead, which is why its {"a.b":null} does not
// match {"a":[1]} while its sort and index keys do treat it as null.
func (v *Value) AppendLeaves(dst []Leaf, path ...string) []Leaf {
	walkLeaves(v, path, func(l Leaf) { dst = append(dst, l) })
	return dst
}

// GetLeaf is the fast path of AppendLeaves: when the path crosses no array
// by a non-numeric segment and does not end in an array index, the leaf set
// has exactly one non-positional entry and GetLeaf returns it (nil for a
// missing leaf) with single=true, at the cost of Get. single=false means
// the caller must resolve the full leaf set.
func (v *Value) GetLeaf(path ...string) (leaf *Value, single bool) {
	for i, seg := range path {
		if v == nil {
			return nil, true
		}
		switch v.t {
		case TypeObject:
			v = v.o.Get(seg)
		case TypeArray:
			n, ok := ParseIndexSegment(seg)
			if !ok {
				return nil, false
			}
			if n < 0 || n >= len(v.a) {
				return nil, true
			}
			if i == len(path)-1 {
				return nil, false // positional leaf
			}
			v = v.a[n]
