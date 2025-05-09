package anyenc

import (
	"encoding/binary"
	"fmt"
	"slices"
	"time"
)

// dateTimeLen is the fixed on-wire payload width of a dateTime (no length
// header): the encoding is [TypeDateTime][8 bytes] = 9 bytes total.
//
// The payload is the signed Unix-millisecond timestamp as a big-endian int64
// with the sign bit flipped (offset-binary, same trick AppendFloat64 uses for
// positive floats), so the byte order equals chronological order for the full
// signed range — pre-1970 values included — and the encoding stays
// bytes.Compare-orderable in index keys.
const dateTimeLen = 8

func appendDateTimeMillis(dst []byte, ms int64) []byte {
	return binary.BigEndian.AppendUint64(dst, uint64(ms)^(1<<63))
}

func dateTimeMillisFromBytes(b []byte) int64 {
	return int64(binary.BigEndian.Uint64(b) ^ (1 << 63))
}

// DateTime returns the value as a UTC time.Time (millisecond precision), or an
// error if v does not contain a dateTime.
func (v *Value) DateTime() (time.Time, error) {
	ms, err := v.DateTimeMillis()
	if err != nil {
		return time.Time{}, err
	}
	return time.UnixMilli(ms).UTC(), nil
}

// DateTimeMillis returns the Unix-millisecond timestamp of a TypeDateTime
// value, or an error if v does not contain a dateTime.
func (v *Value) DateTimeMillis() (int64, error) {
	if v.Type() != TypeDateTime {
		return 0, fmt.Errorf("value doesn't contain dateTime; it contains %s", v.Type())
	}
	// The parser and Arena.NewDateTimeMillis both guarantee len(v.v) == dateTimeLen.
	return dateTimeMillisFromBytes(v.v), nil
}

// GetDateTime returns the dateTime at the given path as a UTC time.Time, or the
