package anyencutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestWalk(t *testing.T) {
	var a = &anyenc.Arena{}
	t.Run("set single key ", func(t *testing.T) {
		v := anyenc.MustParseJson(`{}`)
		require.NoError(t, Walk(a, v, []string{"a"}, true, func(prevValue *anyenc.Value, value *anyenc.Value) (res *anyenc.Value, err error) {
			assert.Equal(t, `{}`, prevValue.String())
			assert.Nil(t, value)
			return a.NewTrue(), nil
		}))
		assert.Equal(t, `{"a":true}`, v.String())
	})
	t.Run("set path key", func(t *testing.T) {
		v := anyenc.MustParseJson(`{}`)
		require.NoError(t, Walk(a, v, []string{"a", "b"}, true, func(prevValue *anyenc.Value, value *anyenc.Value) (res *anyenc.Value, err error) {
			assert.Equal(t, `{}`, prevValue.String())
			assert.Nil(t, value)
			return a.NewTrue(), nil
		}))
		assert.Equal(t, `{"a":{"b":true}}`, v.String())
	})
	t.Run("rewrite key", func(t *testing.T) {
		v := anyenc.MustParseJson(`{"a":1}`)
		require.NoError(t, Walk(a, v, []string{"a"}, true, func(prevValue *anyenc.Value, value *anyenc.Value) (res *anyenc.Value, err error) {
			assert.Equal(t, `{"a":1}`, prevValue.String())
			assert.Equal(t, `1`, value.String())
			return a.NewTrue(), nil
		}))
		assert.Equal(t, `{"a":true}`, v.String())
	})
	t.Run("delete key", func(t *testing.T) {
		v := anyenc.MustParseJson(`{"a":1}`)
		require.NoError(t, Walk(a, v, []string{"a"}, true, func(prevValue *anyenc.Value, value *anyenc.Value) (res *anyenc.Value, err error) {
			assert.Equal(t, `{"a":1}`, prevValue.String())
			assert.Equal(t, `1`, value.String())
			return nil, nil
		}))
		assert.Equal(t, `{}`, v.String())
	})
