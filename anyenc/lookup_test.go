package anyenc

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRawByPath(t *testing.T) {
	var a Arena
	var p Parser

	doc := MustParseJson(`{"id": 7, "name": "x", "nested": {"v": [1.5, -2, 3], "s": "deep"}, "tail": true}`)
	enc := doc.MarshalTo(nil)

	t.Run("top-level", func(t *testing.T) {
		raw, err := p.RawByPath(enc, "name")
		require.NoError(t, err)
		v, _, err := parseValue(raw, &p.c, 0)
		require.NoError(t, err)
		assert.Equal(t, "x", string(v.GetStringBytes()))
	})

	t.Run("nested array", func(t *testing.T) {
		raw, err := p.RawByPath(enc, "nested", "v")
		require.NoError(t, err)
		fs, ok := AppendFloat32s(raw, nil)
		require.True(t, ok)
		assert.Equal(t, []float32{1.5, -2, 3}, fs)
	})

	t.Run("absent key and non-object path", func(t *testing.T) {
		for _, path := range [][]string{{"nope"}, {"name", "deeper"}, {"nested", "nope"}} {
			raw, err := p.RawByPath(enc, path...)
			require.NoError(t, err)
			assert.Nil(t, raw, "path %v", path)
		}
	})

