package vector

import (
	"encoding/binary"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// objectID-like 12-byte ids, the quarrydb default shape.
func docIDs(n int) [][]byte {
	ids := make([][]byte, n)
	for i := range ids {
		b := make([]byte, 12)
		binary.BigEndian.PutUint64(b[:8], uint64(i+1))
		binary.BigEndian.PutUint32(b[8:], 0xABCD0000^uint32(i))
		ids[i] = b
	}
	return ids
}

func TestIDDictRoundTrip(t *testing.T) {
	d := NewIDDict(8)
	ids := docIDs(100)
	for _, id := range ids {
		l, isNew := d.Intern(id)
		require.True(t, isNew)
		require.Equal(t, id, d.ID(l))
	}
	require.Equal(t, 100, d.Len())
	// re-intern is stable, not new
	l0, isNew := d.Intern(ids[0])
	require.False(t, isNew)
	require.Equal(t, uint32(0), l0)

	l, ok := d.Label(ids[42])
	require.True(t, ok)
	require.Equal(t, ids[42], d.ID(l))

	_, ok = d.Delete(ids[42])
	require.True(t, ok)
	require.Equal(t, 99, d.Len())
	_, ok = d.Label(ids[42])
	require.False(t, ok, "deleted id no longer resolves")
}

func TestDocFlatHNSWEndToEnd(t *testing.T) {
	const (
		dim = 32
		n   = 1000
		k   = 10
	)
	vecs, _ := randVectors(n, dim, 4)
	ids := docIDs(n)

	x := NewDocFlatHNSW(dim, L2, 1, n)
	x.g.EfSearch = 64
	for i := range vecs {
		x.Add(ids[i], vecs[i])
	}
