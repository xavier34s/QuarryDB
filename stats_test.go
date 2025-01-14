package quarrydb

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// statsDoc builds a document whose marshaled size comfortably exceeds
// anyenc.CompressMinSize and whose payload is highly compressible.
func statsDoc(id int) *anyenc.Value {
	filler := strings.Repeat("compressible-", 64)
	return anyenc.MustParseJson(fmt.Sprintf(`{"id":%d,"k":%d,"filler":%q}`, id, id%10, filler))
}

func TestCollection_Stats(t *testing.T) {
	const docCount = 200

	t.Run("compression enabled", func(t *testing.T) {
		fx := newFixture(t)
		coll, err := fx.CreateCollection(ctx, "test")
		require.NoError(t, err)
		require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Name: "byK", Fields: []string{"k"}}))

		for i := 0; i < docCount; i++ {
			require.NoError(t, coll.Insert(ctx, statsDoc(i)))
		}

		st, err := coll.Stats(ctx)
		require.NoError(t, err)

		assert.Equal(t, "test", st.Name)
		assert.Equal(t, docCount, st.DocCount)
		assert.True(t, st.CompressionEnabled)
		// Highly compressible filler ⇒ stored form is much smaller.
		assert.Less(t, st.StoredDocsBytes, st.UncompressedDocsBytes)
		assert.Greater(t, st.CompressionRatio, 1.0)

		// Physical sizes are non-zero and the total is internally consistent.
		assert.Greater(t, st.DocsSizeBytes, 0)
		assert.Greater(t, st.IndexesSizeBytes, 0)
		assert.Equal(t, st.DocsSizeBytes+st.IndexesSizeBytes, st.TotalSizeBytes)

		require.Len(t, st.Indexes, 1)
