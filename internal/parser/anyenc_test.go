package parser

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestParse(t *testing.T) {
	t.Run("string", func(t *testing.T) {
		v, err := Parse(`{"some":"doc"}`)
		require.NoError(t, err)
		assert.Equal(t, anyenc.TypeObject, v.Type())
	})
