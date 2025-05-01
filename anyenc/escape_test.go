package anyenc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/klauspost/compress/s2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEscapeStringRoundTrip(t *testing.T) {
	cases := []string{
		"",
		"plain",
		"\x00",
		"\x00\x00\x00",
		"a\x00b",
		"\x00leading",
		"trailing\x00",
		"a\x00\xffb", // data that looks like an escape pair
		"\xff",
		"\x1f",
		strings.Repeat("x\x00", 100),
	}
	for _, s := range cases {
		a := &Arena{}
		enc := a.NewString(s).MarshalTo(nil)
		v, err := Parse(enc)
		require.NoError(t, err, "%q", s)
		assert.Equal(t, s, v.GetString(), "%q", s)
	}
}

func TestEscapeKeyRoundTrip(t *testing.T) {
	cases := []string{
		"",
		"plain",
		"\x00",
		"a\x00b",
		"\x1f\x1f", // leading 0x1F keys keep their old-format literal encoding
		"\x1fkey",
		"\xff", // reserved first byte, emptyKey-prefixed
		"\xffkey",
		"\x00key",
		"key\x1f", // reserved bytes are only special at position 0
		"key\xff",
	}
	for _, key := range cases {
		a := &Arena{}
		obj := a.NewObject()
		obj.Set(key, a.NewNumberInt(42))
		enc := obj.MarshalTo(nil)
		v, err := Parse(enc)
		require.NoError(t, err, "%q", key)
		o, err := v.Object()
		require.NoError(t, err, "%q", key)
		require.Equal(t, 1, o.Len(), "%q", key)
		o.Visit(func(k []byte, vv *Value) {
			assert.Equal(t, key, string(k), "%q", key)
			n, _ := vv.Int()
			assert.Equal(t, 42, n)
		})
	}
}

// Encoded strings must compare (bytes.Compare) exactly like the source strings,
// including strings with embedded zero bytes — that is the invariant index keys
// rely on. Inverted (descending) fields must compare in exactly reversed order
// once a following field is appended — index keys always continue with the
// docId suffix, and a bare inverted field that is an encoding-prefix of another
// (only possible between "a" and "a\x00...") has no defined bare order.
func TestEscapeOrderPreserved(t *testing.T) {
	ss := []string{
		"", "\x00", "\x00\x00", "\x00\x01", "\x01", "a", "a\x00", "a\x00b",
		"a\x01", "ab", "a\xff", "b", "\xff", "\xff\x00",
	}
	a := &Arena{}
	docId := a.NewString("docid")
	for _, s1 := range ss {
		for _, s2s := range ss {
			e1 := a.NewString(s1).MarshalTo(nil)
			e2 := a.NewString(s2s).MarshalTo(nil)
			assert.Equal(t, sign(strings.Compare(s1, s2s)), sign(bytes.Compare(e1, e2)),
				"%q vs %q (% x vs % x)", s1, s2s, e1, e2)

			// the same must hold with a following tuple field appended
