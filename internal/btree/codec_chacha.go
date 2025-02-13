package btree

import (
	"encoding/binary"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

// chachaCodec wraps either ChaCha20-Poly1305 (12-byte nonce) or
// XChaCha20-Poly1305 (24-byte nonce). Per-page layout:
//
//	[ciphertext][tag (16)][nonce (nonceLen)][padding]
//
// Total overhead is rounded up to a multiple of 16 for AES-block-aligned
// reserved-area semantics inherited from SQLCipher conventions.
type chachaCodec struct {
	aead interface {
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
		Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
		NonceSize() int
		Overhead() int
	}
	nonces   *noncePool
	nonceLen int
	overhead int
	onErrorField
}

const (
	chacha20NonceLen  = chacha20poly1305.NonceSize  // 12
	xChaCha20NonceLen = chacha20poly1305.NonceSizeX // 24
	chachaTagLen      = chacha20poly1305.Overhead   // 16
	chachaKeyLen      = chacha20poly1305.KeySize    // 32

	// chacha20Overhead: 12 + 16 = 28 → 32 (aligned to 16).
	chacha20Overhead = 32
	// xChaCha20Overhead: 24 + 16 = 40 → 48 (aligned to 16).
	xChaCha20Overhead = 48
)
