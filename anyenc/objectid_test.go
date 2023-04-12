package anyenc

import (
	"bytes"
	"encoding/hex"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// deterministic ids for order/round-trip assertions.
func mustOID(t *testing.T, h string) ObjectID {
	t.Helper()
	id, err := ObjectIDFromHex(h)
	require.NoError(t, err)
	return id
}

func TestObjectID_ValueRoundTrip(t *testing.T) {
	a := &Arena{}
	id := mustOID(t, "0123456789abcdef01234567")

	enc := a.NewObjectID(id).MarshalTo(nil)
	// Fixed 13 bytes: tag + 12 raw bytes, no length prefix.
	require.Len(t, enc, 1+objectIDLen)
	assert.Equal(t, byte(TypeObjectID), enc[0])
	assert.True(t, bytes.Equal(enc[1:], id[:]))

	v, err := Parse(enc)
	require.NoError(t, err)
	assert.Equal(t, TypeObjectID, v.Type())

	got, err := v.ObjectID()
	require.NoError(t, err)
	assert.Equal(t, id, got)
}

func TestObjectID_InObject(t *testing.T) {
	a := &Arena{}
	id := NewObjectID()
	// quarrydb's primary key field is "id".
	doc := a.NewObject()
	doc.Set("id", a.NewObjectID(id))
	doc.Set("n", a.NewNumberInt(7))

	v, err := Parse(doc.MarshalTo(nil))
	require.NoError(t, err)

	assert.Equal(t, id, v.GetObjectID("id"))
	got, err := v.Get("id").ObjectID()
	require.NoError(t, err)
	assert.Equal(t, id, got)
	assert.Equal(t, 7, v.GetInt("n"))
}

func TestObjectID_Accessors_WrongType(t *testing.T) {
	a := &Arena{}
	v := a.NewString("not an id")

	_, err := v.ObjectID()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "objectID")
