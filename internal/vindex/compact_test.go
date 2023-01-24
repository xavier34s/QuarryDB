package vindex

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestVindexCompact builds an index, churns it with deletes and replaces (which
// only tombstone), then compacts and asserts the tombstones are reclaimed, the
// label space is dense again, and the rebuilt graph still serves the live set
// correctly (self-retrieval + deleted exclusion + recall).
func TestVindexCompact(t *testing.T) {
	const (
		n   = 1500
		dim = 24
		k   = 10
	)
	vecs := randVecs(n, dim, 7)
	db, ix := newTestIndex(t, dim, L2)
	insertAll(t, db, ix, vecs)

	// Churn: delete every 3rd doc, replace every 3rd (i%3==1) with a fresh vector
	// (the replace tombstones the old label). The rest stay as-is.
	live := make(map[int][]float32, n)
	for i := range vecs {
		live[i] = vecs[i]
	}
	repl := randVecs(n, dim, 99)
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < n; i++ {
		switch i % 3 {
		case 0:
			ok, derr := ix.Delete(wtx, docID(i))
			require.NoError(t, derr)
			require.True(t, ok)
			delete(live, i)
		case 1:
			require.NoError(t, ix.Insert(wtx, docID(i), repl[i]))
			live[i] = repl[i]
		}
	}
	require.NoError(t, wtx.Commit())

	// Pre-compaction: tombstones inflate the total above the live count.
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	liveCnt, delCnt, total, err := ix.Counts(rtx)
	require.NoError(t, rtx.Rollback())
	require.NoError(t, err)
	require.Equal(t, len(live), liveCnt)
	require.Greater(t, delCnt, 0, "expected tombstones before compaction")
	require.Greater(t, total, liveCnt, "tombstones should inflate the label space")

	// Compact (its own tx). Use the returned index — the old one's handles point
	// at the now-recreated namespaces.
