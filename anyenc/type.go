package anyenc

import (
	"fmt"
)

const EOS = byte(0)

type Type uint8

const (
	TypeNull               = Type(1)
	TypeNumber             = Type(2)
	TypeString             = Type(3)
	TypeFalse              = Type(4)
	TypeTrue               = Type(5)
	TypeArray              = Type(6)
	TypeObject             = Type(7)
	TypeBinary             = Type(8)
	TypeCompressedObjectS2 = Type(9)
	// TypeVectorF32 stores a packed little-endian []float32 embedding as a single
	// length-prefixed blob (4 bytes/dim) instead of a generic number array — far
	// smaller on disk and decoded zero-copy. Vectors are not orderable (query
	// Rule V: ordering ops against one are always false), but they DO appear in
	// range/sort index keys — an index on a vector-valued field marshals the
	// value into the key, and a descending index stores the inverted form (see
	// iTypeVectorF32 below).
	TypeVectorF32 = Type(10)
	// TypeObjectID stores a 12-byte ObjectID as a fixed-width, memcmp-orderable
	// value: the tag followed by the 12 raw big-endian bytes (no length prefix),
	// 13 bytes total. Unlike vectors, ObjectIDs are orderable and appear in
	// index keys, so an inverted form (iTypeObjectID) exists for reverse indexes.
	TypeObjectID = Type(11)
	// TypeDateTime stores a Unix-millisecond timestamp as a fixed-width,
	// memcmp-orderable value: the tag followed by 8 bytes of offset-binary
	// big-endian int64 millis (sign bit flipped, so pre-1970 sorts first), 9
	// bytes total. Orderable, appears in index keys; iTypeDateTime is the
	// inverted form for reverse indexes.
	TypeDateTime = Type(12)

	iTypeNull               = ^Type(1)
	iTypeNumber             = ^Type(2)
	iTypeString             = ^Type(3)
	iTypeFalse              = ^Type(4)
