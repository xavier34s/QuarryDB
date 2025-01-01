package query

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestElemMatch_Parse(t *testing.T) {
	t.Run("object form", func(t *testing.T) {
		for _, js := range []string{
			`{"a":{"$elemMatch":{"b":1}}}`,
			`{"a":{"$elemMatch":{"b":{"$gt":1},"c":2}}}`,
			`{"a":{"$elemMatch":{"$or":[{"b":1},{"c":2}]}}}`,
			`{"a":{"$elemMatch":{}}}`,
		} {
			f, err := ParseCondition(js)
			require.NoError(t, err, js)
			em, ok := f.(Key).Filter.(ElemMatch)
			require.True(t, ok, js)
			assert.False(t, em.ValueForm, js)
			assert.NotNil(t, em.Cond, js)
		}
	})
	t.Run("value form", func(t *testing.T) {
		for _, js := range []string{
			`{"a":{"$elemMatch":{"$gt":1,"$lt":3}}}`,
			`{"a":{"$elemMatch":{"$eq":1}}}`,
			`{"a":{"$elemMatch":{"$not":{"$gt":1}}}}`,
			`{"a":{"$elemMatch":{"$elemMatch":{"c":1}}}}`,
			`{"a":{"$elemMatch":{"$in":[1,2]}}}`,
		} {
			f, err := ParseCondition(js)
			require.NoError(t, err, js)
