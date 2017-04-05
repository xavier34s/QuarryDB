package quarrydb

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestNewItem(t *testing.T) {
	t.Run("with id", func(t *testing.T) {
		doc := `{"id":"myId","key":"value"}`
		val, _ := anyenc.ParseJson(doc)
		it, err := newItem(val)
		require.NoError(t, err)
		assert.Equal(t, doc, it.val.String())
	})
