package anyencutil

import (
	"bytes"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

type Value struct {
	Value *anyenc.Value
	p     *anyenc.Parser
	buf   []byte
}

func (v *Value) FillCopy(fv *anyenc.Value) {
	v.buf = fv.MarshalTo(v.buf[:0])
	if v.p == nil {
		v.p = &anyenc.Parser{}
	}
	v.Value, _ = v.p.Parse(v.buf)
	return
}

func (v *Value) Equal(b *anyenc.Value) bool {
	return Equal(v.Value, b)
}

// Equal checks if two JSON values are equal
func Equal(a, b *anyenc.Value) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Type() {
	case anyenc.TypeArray:
		return equalArray(a, b)
