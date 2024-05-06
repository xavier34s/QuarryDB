// ObjectID support. The type and generator are adapted from
// gopkg.in/mgo.v2/bson by Gustavo Niemeyer (BSON ObjectId).

package anyenc

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"time"
)

// objectIDLen is the fixed on-wire payload width of an ObjectID (no length
// header): the encoding is [TypeObjectID][12 raw bytes] = 13 bytes total.
const objectIDLen = 12

// ErrInvalidHex indicates that a hex string cannot be converted to an ObjectID.
var ErrInvalidHex = errors.New("the provided hex string is not a valid ObjectID")

// ObjectID is a 12-byte BSON-style identifier: a 4-byte big-endian Unix
// timestamp (seconds), 5 process-unique random bytes, and a 3-byte big-endian
// counter. It is a first-class anyenc value type (TypeObjectID) and encodes as a
// fixed 13 bytes (tag + 12 raw bytes). Because the layout is big-endian, the
// encoding is byte-for-byte (bytes.Compare) orderable and therefore time-sortable.
type ObjectID [objectIDLen]byte

// NilObjectID is the zero value for ObjectID.
var NilObjectID ObjectID

var objectIDCounter = readRandomUint32()
var processUnique = processUniqueBytes()

// NewObjectID generates a new ObjectID stamped with the current time.
func NewObjectID() ObjectID {
	return NewObjectIDFromTimestamp(time.Now())
}

// NewObjectIDFromTimestamp generates a new ObjectID whose timestamp part is the
// given time.
func NewObjectIDFromTimestamp(timestamp time.Time) ObjectID {
	var b [objectIDLen]byte
	binary.BigEndian.PutUint32(b[0:4], uint32(timestamp.Unix()))
	copy(b[4:9], processUnique[:])
	putObjectIDUint24(b[9:12], atomic.AddUint32(&objectIDCounter, 1))
	return b
}

// ObjectIDFromHex creates a new ObjectID from a 24-character hex string. It
// returns ErrInvalidHex if the string is not a valid ObjectID.
func ObjectIDFromHex(s string) (ObjectID, error) {
	if len(s) != 2*objectIDLen {
