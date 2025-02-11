package anyenc

import (
	"fmt"
	"time"
)

// AppendAnyValue appends encoded value to b. Supports only simple go types.
func AppendAnyValue(b []byte, v any) []byte {
	if v == nil {
		return append(b, uint8(TypeNull))
	}

	switch tv := v.(type) {
	case string:
		// Escape exactly like Value.MarshalTo, so keys built here (e.g. FindId)
		// match keys built by marshaling the document.
		b = append(b, uint8(TypeString))
		b = appendEscaped(b, s2b(tv))
		b = append(b, EOS)
	case []byte:
		b = append(b, uint8(TypeString))
		b = appendEscaped(b, tv)
		b = append(b, EOS)
	case uint:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case uint8:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case uint16:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case uint32:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case uint64:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case int:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case int8:
		b = append(b, uint8(TypeNumber))
		b = AppendNumber(b, tv)
	case int16:
