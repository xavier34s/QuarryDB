package anyencutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestCopy(t *testing.T) {
	t.Run("all types round-trip", func(t *testing.T) {
		var cases = []string{
			`null`,
			`true`,
			`false`,
			`0`,
			`-1.5`,
			`"str"`,
			`""`,
			`[]`,
			`[0,"1",2.2,null,true]`,
			`{}`,
			`{"a":1,"b":"2","c":[1,2,{"d":null}],"e":{"f":{"g":false}}}`,
		}
		a := &anyenc.Arena{}
		for _, src := range cases {
			orig := anyenc.MustParseJson(src)
			cp := Copy(a, orig)
			assert.True(t, Equal(orig, cp), src)
		}
	})

	t.Run("binary and vector", func(t *testing.T) {
		ba := &anyenc.Arena{}
		orig := ba.NewObject()
		orig.Set("bin", ba.NewBinary([]byte{1, 2, 3}))
		orig.Set("vec", ba.NewVectorF32([]float32{1.5, -2.5, 3}))

		a := &anyenc.Arena{}
		cp := Copy(a, orig)
		assert.True(t, Equal(orig, cp))
	})

