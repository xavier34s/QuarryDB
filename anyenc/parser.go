package anyenc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/klauspost/compress/s2"
	"github.com/valyala/fastjson"
)

// maxParseDepth bounds container nesting during parse. Without it, corrupt
// bytes (e.g. a long run of array tags) drive unbounded recursion and kill
// the process with an unrecoverable stack overflow.
const maxParseDepth = 512

// maxDecompressedSize bounds the decoded size of a compressed object. The
// size claim lives in the s2 block header, so a few corrupt bytes could
// otherwise demand a multi-gigabyte allocation before any data is verified.
const maxDecompressedSize = 1 << 30

var (
	valueTrue  = &Value{t: TypeTrue}
	valueFalse = &Value{t: TypeFalse}
	valueNull  = &Value{t: TypeNull}
)

// MustParse parses bytes to Value. Panics in case of error
func MustParse(b []byte) *Value {
	if v, err := Parse(b); err == nil {
		return v
	} else {
		panic(err)
	}
}

// Parse parses bytes to Value
func Parse(b []byte) (*Value, error) {
	p := &Parser{}
	return p.Parse(b)
}

// MustParseJson parses Value from json string. Panics in case of error
func MustParseJson(jsonString string) *Value {
	if v, err := ParseJson(jsonString); err == nil {
		return v
	} else {
		panic(err)
	}
}

// ParseJson parses Value from json string
func ParseJson(jsonString string) (*Value, error) {
	jv, err := fastjson.Parse(jsonString)
	if err != nil {
		return nil, err
	}
	a := &Arena{}
	return a.NewFromFastJson(jv), nil
}

// Parser parses encoded bytes.
//
// Parser may be re-used for subsequent parsing.
//
// Parser cannot be used from concurrent goroutines.
// Use per-goroutine parsers or ParserPool instead.
type Parser struct {
	b []byte
	c cache
}

// Parse parses encoded bytes, copying them into an internal buffer.
//
// The returned value is valid until the next call to Parse*.
func (p *Parser) Parse(b []byte) (v *Value, err error) {
	p.c.reset()
	p.b = slices.Grow(p.b[:0], len(b))[:len(b)]
	copy(p.b, b)
	var tail []byte
	v, tail, err = parseValue(p.b, &p.c, 0)
	if err != nil {
		return nil, err
	}
	if len(tail) != 0 {
		return nil, fmt.Errorf("unexpected tail")
	}
	return
}

// ParseOwned parses encoded bytes without copying them. The caller must
// guarantee that b will not be modified until the returned Value is no
// longer used. This avoids the allocation and copy overhead of Parse.
//
// The returned value is valid until the next call to Parse*/ParseOwned,
// or until b is modified — whichever comes first.
func (p *Parser) ParseOwned(b []byte) (v *Value, err error) {
	p.c.reset()
	var tail []byte
	v, tail, err = parseValue(b, &p.c, 0)
	if err != nil {
		return nil, err
	}
	if len(tail) != 0 {
		return nil, fmt.Errorf("unexpected tail")
	}
	return
}

// ApproxSize returns approximate size of parser cache.
// Excludes reusable scratch buffers (decompBuf, input copy) that are
// deliberately kept to avoid re-allocation on subsequent calls.
func (p *Parser) ApproxSize() int {
	return p.c.approxSizeValues()
}

// TrimScratch frees the reusable scratch buffers (decompBuf, input copy) when
// their combined retained capacity exceeds limit. They are excluded from
// ApproxSize by design — kept so consecutive large-document parses don't
// re-allocate — but without a bound a single huge document pins its high-water
// mark in a pooled parser forever, invisible to the pool's size accounting.
// The bound is on the SUM (each buffer just under the limit would otherwise
// retain ~2x); decompBuf is sacrificed first, then the input copy only if it
// alone still exceeds the limit, so what remains is always <= limit. Limit <= 0
// keeps everything.
func (p *Parser) TrimScratch(limit int) {
	if limit <= 0 || cap(p.b)+cap(p.c.decompBuf) <= limit {
		return
	}
	p.c.decompBuf = nil
	if cap(p.b) > limit {
		p.b = nil
	}
}

func parseValue(b []byte, c *cache, depth int) (v *Value, tail []byte, err error) {
	if len(b) == 0 {
		return nil, nil, fmt.Errorf("expected value, but got 0 byte")
	}
	// Index keys store reverse-flagged fields bitwise-inverted (see
	// index.go writeValues / anyenc.Tuple.AppendInverted). An inverted
	// field's leading tag byte is ^Type(n) (e.g. iTypeNumber=0xFD), which
	// the normal switch below treats as an unknown type. The readers that
	// skip over such fields (Tuple.OffsetAfter/FieldBytes/ReadBytes, which
	// call parseValue with c==nil) only need the correct field LENGTH, never
	// a decoded *Value. So we normalize the inverted tag to its base type and
	// run the same length computation, scanning for the inverted terminator
	// (^EOS == 0xFF) where the normal path uses EOS. Decoding inverted bytes
