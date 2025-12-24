package anyenc

import (
	"fmt"
	"unsafe"
)

// TypeVectorF32 stores an embedding as a packed little-endian []float32 blob.
// On little-endian hosts (amd64/arm64) encode and decode are a single bulk copy
// and reads are zero-copy. NOTE (prototype): the packed bytes use host byte
// order; a production version should encode/decode explicit little-endian and
// guarantee 4-byte alignment of the decode buffer.

// appendVectorF32LE appends vec as packed float32 bytes (host order) to dst.
func appendVectorF32LE(dst []byte, vec []float32) []byte {
	if len(vec) == 0 {
		return dst
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(&vec[0])), len(vec)*4)
	return append(dst, src...)
}

// bytesAsF32 reinterprets packed float32 bytes as a []float32 (zero-copy).
func bytesAsF32(b []byte) []float32 {
	if len(b) < 4 {
		return nil
	}
	return unsafe.Slice((*float32)(unsafe.Pointer(&b[0])), len(b)/4)
}

// VectorF32 returns the embedding for a TypeVectorF32 value, or an error if the
// value is not a vector. The result is a zero-copy view valid until the parser
