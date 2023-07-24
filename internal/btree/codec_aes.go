package btree

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"fmt"
)

// aesCodecOverhead is the per-page overhead: 16-byte GCM tag + 12-byte
// GCM nonce = 28 bytes, rounded up to 32 for AES block alignment. Must
// stay a multiple of 16.
const aesCodecOverhead = 32

// aesNonceLen is the GCM standard nonce length.
const aesNonceLen = 12

// aesTagLen is the GCM authentication tag length.
const aesTagLen = 16

// aesCodec implements Codec using AES-256-GCM. One instance per DB — the
// underlying cipher.AEAD is safe for concurrent use from writer and all
// readers.
//
// Per-page layout (pageSize = 4096, bodyLen = 4064):
//
//	[ciphertext (bodyLen)] [tag (16)] [nonce (12)] [padding (4)]
//	 0                      bodyLen    bodyLen+16  bodyLen+28    bodyLen+32
//
// This keeps ciphertext and tag contiguous, matching GCM Seal/Open's
// expected input/output format, so neither path needs a scratch copy.
// Padding at the tail keeps the total overhead a multiple of 16 (AES
// block size), which is the SQLCipher convention for reserve areas.
type aesCodec struct {
	aead   cipher.AEAD
	nonces *noncePool
	onErrorField
}

// NewAESCodec constructs the default codec. key must be exactly 32 bytes
// (AES-256). Callers derive the key via DeriveKey (passphrase path) or
// supply it directly (raw-key path).
func NewAESCodec(key []byte) (Codec, error) {
	if len(key) != KeyLen {
		return nil, fmt.Errorf("btree: AES codec requires %d-byte key, got %d", KeyLen, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("btree: aes.NewCipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
