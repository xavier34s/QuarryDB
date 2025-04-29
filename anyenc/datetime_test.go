package anyenc

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDateTime_ValueRoundTrip(t *testing.T) {
	a := &Arena{}
	ts := time.Date(2026, 8, 5, 17, 0, 0, 123e6, time.UTC)

	enc := a.NewDateTime(ts).MarshalTo(nil)
	// Fixed 9 bytes: tag + 8 offset-binary millis bytes, no length prefix.
	require.Len(t, enc, 1+dateTimeLen)
	assert.Equal(t, byte(TypeDateTime), enc[0])

	v, err := Parse(enc)
	require.NoError(t, err)
	assert.Equal(t, TypeDateTime, v.Type())

	got, err := v.DateTime()
	require.NoError(t, err)
	assert.Equal(t, ts, got)

	ms, err := v.DateTimeMillis()
	require.NoError(t, err)
	assert.Equal(t, ts.UnixMilli(), ms)
}

func TestDateTime_MillisTruncation(t *testing.T) {
	a := &Arena{}
	ts := time.Date(2026, 8, 5, 17, 0, 0, 123456789, time.UTC)
	got, err := a.NewDateTime(ts).DateTime()
	require.NoError(t, err)
	assert.Equal(t, ts.Truncate(time.Millisecond), got)
}

func TestDateTime_EncodedOrder(t *testing.T) {
	// Chronological order must equal byte order of the encoding, across the
	// signed range: pre-1970 negatives, zero, and extremes.
	millis := []int64{
		-1 << 62,
		time.Date(1799, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(),
		-1,
		0,
		1,
		time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC).UnixMilli(),
		1 << 62,
	}
	require.True(t, slices.IsSorted(millis))
	a := &Arena{}
	var prev []byte
