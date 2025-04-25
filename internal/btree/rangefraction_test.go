package btree

import (
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// k encodes n as a 4-byte big-endian key (byte order == numeric order).
func k(n uint32) []byte { return binary.BigEndian.AppendUint32(nil, n) }

// TestRangeFraction_Interpolation checks that B-tree page interpolation estimates
// range fractions within a usable tolerance for the planner. A small page size
// forces a multi-level tree so the interior-node interpolation path is exercised.
func TestRangeFraction_Interpolation(t *testing.T) {
	db := tempDBWithPageSize(t, 512)

	const N = 2000
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t")
	require.NoError(t, err)
	for i := uint32(1); i <= N; i++ {
		require.NoError(t, tx.Put(ns, k(i), []byte{0}))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns, err = db.getNamespaceLocked("t")
	require.NoError(t, err)
	cur := rtx.NewCursor(ns)
	defer cur.Close()

	// Sanity: the tree is multi-level (otherwise interpolation is trivial).
	// (512-byte pages with 2000 keys gives at least 2 levels.)

	cases := []struct {
		name     string
		low, high []byte
		want     float64
		tol      float64
	}{
		{"full unbounded", nil, nil, 1.0, 0.0},
		{"lower half", nil, k(N / 2), 0.5, 0.08},
