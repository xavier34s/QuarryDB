package vindex

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// Every build of an index has an identity, persisted in its meta record
// and carried by every object opened for it; a compaction is a new build.
func TestBuildIdentity(t *testing.T) {
	const dim = 8
	db, err := btree.Open(":memory:", btree.Options{InMemory: true})
	require.NoError(t, err)
	defer db.Close()
	params := Params{Dim: dim, Metric: L2, EfSearch: 64}
	vecs := randVecs(20, dim, 7)
	ids := make([][]byte, len(vecs))
	for i := range ids {
		ids[i] = docID(i)
	}

	wtx, err := db.BeginWrite()
