package anyenc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/klauspost/compress/s2"
)

// lookup.go implements lazy field extraction: reading one field's raw encoded
// bytes out of an encoded document without building the *Value tree. The
// brute-force vector scan reads one vector field from every document on every
// query; a full Parse there costs ~70% of query time (tree build + per-element
// Value churn). RawByPath walks objects key-by-key and skips non-matching
// values with the parser's existing length-only mode (parseValue with c=nil).

// RawByPath returns the raw encoded bytes (leading tag included) of the value
// at the given path inside an encoded document, without building a value tree.
// A compressed document is decompressed into the parser's reusable buffer
// first — the returned slice may alias it and is only valid until the next
// call on this parser. Returns nil when the path is absent. Only valid for
// stored documents (no inverted index-key forms).
func (p *Parser) RawByPath(doc []byte, path ...string) ([]byte, error) {
	// Blocked-by-array maps to nil in both variants, so exact can be dropped.
	raw, _, err := p.RawByPathChecked(doc, path...)
	return raw, err
}

// ValidateRaw checks that b is one structurally well-formed encoded value with
// nothing trailing, using the parser's length-only mode — the same walk a full
// parse performs, minus the Value tree. Callers that skip the full parse for
// speed (the raw-filter reject path) use it to keep the parse error surface:
// corruption anywhere in the document still fails, it is not silently skipped.
func ValidateRaw(b []byte) error {
	_, tail, err := parseValue(b, nil, 0)
	if err != nil {
		return err
	}
	if len(tail) != 0 {
		return fmt.Errorf("unexpected tail")
	}
	return nil
}

// RawByPathChecked is RawByPath with an exactness signal for callers that must
// mirror Value.Get semantics precisely. exact=false means the raw walk hit a
// TypeArray container at a path segment — Value.Get would descend into it when
// the segment is a valid numeric index, so the caller must fall back to a full
// parse to decide. When exact=true, the result (including nil for an absent
// path) is byte-for-byte what MarshalTo of Get's result would produce.
func (p *Parser) RawByPathChecked(doc []byte, path ...string) (raw []byte, exact bool, err error) {
	b, blocked, err := p.rawSeek(doc, path)
	if err != nil || blocked {
		return nil, false, err
	}
	if b == nil {
		return nil, true, nil
	}
	tail, err := skipLen(b, len(path))
	if err != nil {
		return nil, false, err
	}
	return b[:len(b)-len(tail)], true, nil
}

// Float32sByPath decodes the vector field at path directly into buf — the
// fused RawByPath + AppendFloat32s: the decode self-terminates, so the value
// is walked once instead of twice (skip-parse for length, then decode).
// ok=false when the path is absent or the value is not a vector.
func (p *Parser) Float32sByPath(doc []byte, buf []float32, path ...string) ([]float32, bool, error) {
	b, _, err := p.rawSeek(doc, path)
	if err != nil || b == nil {
		return buf, false, err
	}
	out, ok := AppendFloat32s(b, buf)
	return out, ok, nil
}

// DecodedDoc returns the document with a compressed root decoded. For an
