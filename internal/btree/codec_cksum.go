package btree

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/zeebo/xxh3"
)

// cksumOverhead is the cksumCodec's per-page reserved-trailer size. Equal to
// the XXH3-128 output size (16 bytes), which also satisfies the codec
// contract's 16-byte alignment requirement.
const cksumOverhead = 16

// cksumCodec is a no-encrypt Codec that stamps an XXH3-128 hash into the
// page trailer and verifies it on read. Conceptually mirrors SQLite's
// cksumvfs (https://sqlite.org/cksumvfs.html), but with XXH3 instead of
// Fletcher and a 16-byte trailer instead of 8 (for AES-block alignment
// with the AEAD codecs).
//
// Trailer layout (last 16 bytes of every page):
//
//	[pageSize-16 .. pageSize-8]  Lo  uint64 (XXH3.Lo, little-endian)
//	[pageSize-8  .. pageSize  ]  Hi  uint64 (XXH3.Hi, little-endian)
//
// Hash input is page[start..pageSize-16], where start is 0 for pages 2+
// and dbHeaderSize (100) for page 1 (because encryptPageWithCodec keeps
// the page-1 DB header as a plaintext prefix). The codec sees only the
// post-prefix slice; the page-1 DB header is therefore NOT covered by
// the per-page checksum. SQLite-format invariants in the header are
// validated separately by dbHeader.deserialize at open time.
type cksumCodec struct {
	// verify is 1 when verify-on-read is on. When 0, mismatches are
	// detected (and OnError still fires) but the read returns the
	// page bytes instead of an error. Mirrors PRAGMA
	// checksum_verification.
	verify atomic.Uint32
	// onErrorField provides SetOnError + fire. Shared across all codecs.
	onErrorField
}

// newCksumCodec returns a cksumCodec with verify-on-read enabled.
func newCksumCodec() *cksumCodec {
	c := &cksumCodec{}
	c.verify.Store(1)
	return c
}

func (c *cksumCodec) Overhead() int { return cksumOverhead }

// SetVerify toggles verify-on-read at runtime. Mirror of PRAGMA
// checksum_verification = ON/OFF.
func (c *cksumCodec) SetVerify(on bool) {
	if on {
		c.verify.Store(1)
	} else {
		c.verify.Store(0)
	}
}

// VerifyOn reports the current verify-on-read state.
func (c *cksumCodec) VerifyOn() bool { return c.verify.Load() == 1 }

// Encrypt copies src→dst and writes the XXH3-128 of dst[:len(src)-16]
// into the trailing 16 bytes of dst.
func (c *cksumCodec) Encrypt(dst, src []byte, pgno uint32, _ *aeadScratch) ([]byte, error) {
	if len(dst) < len(src) {
		panic("btree: cksumCodec.Encrypt: dst too short")
	}
	if len(src) < cksumOverhead+8 {
