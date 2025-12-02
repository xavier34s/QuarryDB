package fts

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sf builds a single-field posting (field 0), the common case: FieldMask = 1,
// one TF = len(positions).
func sf(docID uint64, pos ...uint32) Posting {
	return Posting{DocID: docID, Fields: 1, FieldTF: []uint32{uint32(len(pos))}, Positions: pos}
}

func TestChunk_RoundTrip(t *testing.T) {
	in := []Posting{
		sf(3, 0, 5, 17),
		sf(4, 2),
		sf(130, 0, 1, 2, 3),
		sf(9001, 42),
	}
	blob := AppendChunk(nil, in)
	assert.Equal(t, byte(PostingsVersion), blob[0])

	out, err := DecodeChunk(nil, blob)
	require.NoError(t, err)
	assert.Equal(t, in, out)
}

func TestChunk_MultiField_RoundTrip(t *testing.T) {
	// Field 0 (title) + field 2 (tag): mask = 0b101, TFs in ascending field order.
	in := []Posting{
		{DocID: 1, Fields: 0b101, FieldTF: []uint32{1, 2}, Positions: []uint32{0, 200, 201}},
		{DocID: 2, Fields: 0b010, FieldTF: []uint32{3}, Positions: []uint32{100, 101, 102}},
	}
	out, err := DecodeChunk(nil, AppendChunk(nil, in))
	require.NoError(t, err)
	assert.Equal(t, in, out)
}

func TestChunkReader_FieldTFAccessor(t *testing.T) {
	in := []Posting{{DocID: 7, Fields: 0b1010, FieldTF: []uint32{4, 9}, Positions: make([]uint32, 13)}}
	// fill positions ascending so decode is valid
	for i := range in[0].Positions {
		in[0].Positions[i] = uint32(i)
	}
	r, err := NewChunkReader(AppendChunk(nil, in))
	require.NoError(t, err)
	require.True(t, r.Next())
	assert.Equal(t, uint64(0b1010), r.FieldMask())
	assert.Equal(t, uint32(0), r.FieldTF(0))
	assert.Equal(t, uint32(4), r.FieldTF(1)) // first set bit
	assert.Equal(t, uint32(0), r.FieldTF(2))
	assert.Equal(t, uint32(9), r.FieldTF(3)) // second set bit
	assert.Equal(t, uint32(13), r.TF())      // total
	assert.Equal(t, []uint32{4, 9}, r.AppendFieldTFs(nil))
}

func TestChunk_SingleDoc(t *testing.T) {
	in := []Posting{sf(0, 0)}
	out, err := DecodeChunk(nil, AppendChunk(nil, in))
	require.NoError(t, err)
	assert.Equal(t, in, out)
