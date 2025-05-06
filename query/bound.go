package query

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

type Bound struct {
	Start, End   anyenc.Tuple
	prefix       anyenc.Tuple
	StartInclude bool
	EndInclude   bool
	// startEdge/endEdge mark an endpoint that is a type-bracket edge rather
	// than a value: Comp.IndexBounds clamps every ordering op to its operand's
	// bracket ($lt X gets a [<tag> Start, $gt X a <next tag>) End). The planner
	// may open such an endpoint back up when it needs the index's own order
	// over possibly-multikey data — widening to the pre-bracketing range is
	// sound and costs nothing that range did not already cost, while opening
	// a VALUE cut could turn a point seek into a scan. The planner keeps the
	// marks through its stored-space transform: an edge endpoint is exact as
	// it stands (no key-suffix pad) and orders bytewise among inverted Starts.
	startEdge, endEdge bool
	// startPad/endPad record the planner's key-suffix pads (enc(v)‖0xFF) so
	// Explain renders the logical bound rather than the padded key.
	startPad, endPad bool
}

// StartIsTypeEdge reports whether Start is a bracket edge (see Bound).
func (b Bound) StartIsTypeEdge() bool { return b.startEdge }

// EndIsTypeEdge reports whether End is a bracket edge (see Bound).
func (b Bound) EndIsTypeEdge() bool { return b.endEdge }

// WithTypeEdges returns b with its edge marks set (planner use: the marks must
// follow an endpoint through inversion and tuple concatenation).
func (b Bound) WithTypeEdges(start, end bool) Bound {
	b.startEdge, b.endEdge = start, end
	return b
}

// PadExclusiveStart makes an exclusive Start exact on full keys: entry keys
// are enc(v)‖suffix, so (enc(v) becomes [enc(v)‖0xFF — v's own entries
// (suffix byte < 0xFF) fall below it, the escape continuations enc(v)‖0xFF…
// stay admitted. The append reallocates (bound bytes are cap == len).
func (b Bound) PadExclusiveStart() Bound {
	b.Start = append(b.Start, 0xff)
	b.StartInclude, b.startPad = true, true
	return b
}

// PadInclusiveEnd extends an inclusive End to every key suffix: enc(v)‖0xFF.
func (b Bound) PadInclusiveEnd() Bound {
	b.End = append(b.End, 0xff)
	b.endPad = true
	return b
}

// PadInclusiveEnds is PadInclusiveEnd over every bound with an inclusive End,
// in place. The padded keys that need new storage share one buffer, so a
// $in of n values pays one allocation instead of n; an End with spare
// capacity (the planner's tuple arena reserves the byte) is padded where it
// is, exactly as PadInclusiveEnd would.
func (bs Bounds) PadInclusiveEnds() Bounds {
	size := 0
	for i := range bs {
		b := &bs[i]
		if len(b.End) > 0 && b.EndInclude && cap(b.End) == len(b.End) {
			size += len(b.End) + 1
		}
	}
	var buf []byte
	if size > 0 {
		buf = make([]byte, 0, size)
	}
	for i := range bs {
		b := &bs[i]
		if len(b.End) == 0 || !b.EndInclude {
			continue
		}
		if cap(b.End) > len(b.End) {
			b.End = append(b.End, 0xff)
		} else {
			off := len(buf)
			buf = append(buf, b.End...)
			buf = append(buf, 0xff)
			b.End = buf[off:len(buf):len(buf)]
		}
		b.endPad = true
	}
	return bs
}

// OpenStart returns b with an open lower side.
func (b Bound) OpenStart() Bound {
	b.Start, b.StartInclude, b.startEdge = nil, false, false
	return b
}

// OpenEnd returns b with an open upper side.
func (b Bound) OpenEnd() Bound {
	b.End, b.EndInclude, b.endEdge = nil, false, false
	return b
}

func (b Bound) String() string {
	stripTrailing0xff := func(k anyenc.Tuple) anyenc.Tuple {
		if len(k) > 0 && k[len(k)-1] == 0xff {
			return k[:len(k)-1]
		}
		return k
	}
	// edge: a bare type tag is a bracket edge (Comp.IndexBounds), not a value;
	// a reverse index stores it inverted.
	render := func(k anyenc.Tuple, edge bool) string {
		if len(b.prefix) != 0 && len(k) > len(b.prefix) {
			k = k[len(b.prefix):]
		}
		if edge && len(k) == 1 {
			if k[0] >= 0x80 {
				return "<^" + anyenc.Type(^k[0]).String() + ">"
			}
			return "<" + anyenc.Type(k[0]).String() + ">"
		}
		return k.String()
	}

	var as, bs string
	if len(b.Start) == 0 || bytes.Equal(b.prefix, b.Start) || bytes.Equal(append(b.prefix, 255), b.Start) {
		as = "[-inf"
	} else {
		switch {
		case b.startPad: // logical bound is exclusive at the unpadded key
