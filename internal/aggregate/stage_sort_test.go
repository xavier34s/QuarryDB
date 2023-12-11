package aggregate

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSortStage(t *testing.T) {
	t.Run("single field asc desc", func(t *testing.T) {
		rows := []string{`{"id":1,"v":3}`, `{"id":2,"v":1}`, `{"id":3,"v":2}`}
		got := runPipeline(t, newSliceSource(rows...), `[{"$sort": {"v": 1}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"id":2,"v":1}`, `{"id":3,"v":2}`, `{"id":1,"v":3}`), got)

		got = runPipeline(t, newSliceSource(rows...), `[{"$sort": {"v": -1}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"id":1,"v":3}`, `{"id":3,"v":2}`, `{"id":2,"v":1}`), got)
	})

	t.Run("multi field", func(t *testing.T) {
		got := runPipeline(t, newSliceSource(
			`{"id":1,"a":"x","b":2}`,
			`{"id":2,"a":"y","b":1}`,
			`{"id":3,"a":"x","b":1}`,
		), `[{"$sort": {"a": 1, "b": -1}}]`, Limits{})
		assert.Equal(t, jsonRows(t,
			`{"id":1,"a":"x","b":2}`,
			`{"id":3,"a":"x","b":1}`,
			`{"id":2,"a":"y","b":1}`,
		), got)
	})

	t.Run("missing sorts as null first", func(t *testing.T) {
		got := runPipeline(t, newSliceSource(
			`{"id":1,"v":1}`,
			`{"id":2}`,
		), `[{"$sort": {"v": 1}}]`, Limits{})
		assert.Equal(t, jsonRows(t, `{"id":2}`, `{"id":1,"v":1}`), got)
	})

	t.Run("stable on equal keys", func(t *testing.T) {
		var rows []string
		for i := 1; i <= 30; i++ {
			rows = append(rows, fmt.Sprintf(`{"id":%d,"k":%d}`, i, i%3))
		}
		got := runPipeline(t, newSliceSource(rows...), `[{"$sort": {"k": 1}}]`, Limits{})
		require.Len(t, got, 30)
		// Within each key bucket, ids must be in source order.
		var lastK, lastId float64 = -1, -1
		for _, j := range got {
			var k, id float64
			_, err := fmt.Sscanf(j, `{"id":%v,"k":%v}`, &id, &k)
			require.NoError(t, err)
			if k == lastK {
				assert.Greater(t, id, lastId, "stable order violated in %s", j)
			}
			lastK, lastId = k, id
		}
	})
