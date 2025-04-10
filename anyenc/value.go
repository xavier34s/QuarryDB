package anyenc

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"unsafe"

	"github.com/klauspost/compress/s2"
	"github.com/valyala/fastjson"
)

var valueSize = unsafe.Sizeof(Value{})

// Value represents one decoded value.
type Value struct {
	o Object
	a []*Value
	v []byte
	n float64
	t Type
}

type keyValue struct {
	key   string
	value *Value
}

// Set sets a (key, value) entry in the array or object v.
func (v *Value) Set(key string, value *Value) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.o.Set(key, value)
		return
	}
	if v.t == TypeArray {
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 {
			return
		}
		v.SetArrayItem(idx, value)
	}
}

// Del deletes a value by key.
func (v *Value) Del(key string) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.o.Del(key)
		return
	}
	if v.t == TypeArray {
		n, err := strconv.Atoi(key)
		if err != nil || n < 0 || n >= len(v.a) {
			return
		}
		v.a = append(v.a[:n], v.a[n+1:]...)
	}
}

// SetArrayItem sets the value in the array v at the specified index.
func (v *Value) SetArrayItem(idx int, value *Value) {
	if v == nil || v.t != TypeArray {
		return
	}
	for idx >= len(v.a) {
		v.a = append(v.a, valueNull)
	}
	v.a[idx] = value
}

// Get returns a value by the given key path.
//
// Array indexes may be represented as decimal numbers in keys.
//
// Returns nil for non-existing key paths.
//
// The returned value is valid until Parse is called on the parser that returned v.
func (v *Value) Get(keys ...string) *Value {
	if v == nil {
		return nil
	}
	for _, key := range keys {
		if v.t == TypeObject {
			v = v.o.Get(key)
			if v == nil {
				return nil
			}
		} else if v.t == TypeArray {
			n, ok := ParseIndexSegment(key)
			if !ok || n < 0 || n >= len(v.a) {
				return nil
			}
			v = v.a[n]
		} else {
			return nil
		}
	}
	return v
}

// Float64 returns the value as a float64 or an error if it's not a number.
func (v *Value) Float64() (float64, error) {
	if v.Type() != TypeNumber {
		return 0, fmt.Errorf("value doesn't contain number; it contains %s", v.Type())
	}
	return v.n, nil
}

// Int returns the value as an int or an error if it's not a number.
func (v *Value) Int() (int, error) {
	n, err := v.Float64()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// StringBytes returns the value as a byte slice or an error if it's not a string.
// Warning: the returned value is not a copy.
func (v *Value) StringBytes() ([]byte, error) {
	if v.Type() != TypeString {
		return nil, fmt.Errorf("value doesn't contain string; it contains %s", v.Type())
	}
	return v.v, nil
}

// Bytes returns the binary data for a binary type or an error if it's not binary.
// Warning: the returned value is not a copy.
func (v *Value) Bytes() ([]byte, error) {
	if v.Type() != TypeBinary {
		return nil, fmt.Errorf("value doesn't contain binary; it contains %s", v.Type())
	}
	return v.v, nil
}

// AppendBytes appends binary data to the given byte slice from a binary type value.
func (v *Value) AppendBytes(b []byte) ([]byte, error) {
	if r, err := v.Bytes(); err != nil {
		return nil, err
	} else {
		return append(b, r...), nil
	}
}

// Array returns the value as an array of values or an error if it's not an array.
func (v *Value) Array() ([]*Value, error) {
	if v.Type() != TypeArray {
		return nil, fmt.Errorf("value doesn't contain array; it contains %s", v.Type())
