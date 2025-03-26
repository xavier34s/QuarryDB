package bitmap

import "math/bits"

// Bitmap256 is a bitmap of 256 elements.
type Bitmap256 [4]uint64

// Set sets the bit at position pos to true.
func (v Bitmap256) Set(pos uint8) Bitmap256 {
	v[pos>>6] |= 1 << (pos & 63)
	return v
}

// Clear sets the bit at position pos to false.
func (v Bitmap256) Clear(pos uint8) Bitmap256 {
	v[pos>>6] &= ^(1 << (pos & 63))
	return v
}

// Get returns the bit value at position pos.
func (v Bitmap256) Get(pos uint8) bool {
	return ((v[pos>>6] >> (pos & 63)) & 1) == 1
}

// Or returns a new Bitmap256 that is the bitwise OR of the current bitmap and the given bitmap.
func (v Bitmap256) Or(b Bitmap256) Bitmap256 {
	return Bitmap256{
