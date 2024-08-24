package btree

// Page encryption in this package is an independent Go implementation that
// follows design conventions from SQLCipher (BSD-3-Clause, Zetetic LLC) —
// reserved-tail page overhead, the page-1 plaintext-prefix rule, and PBKDF2
// key derivation — using Go-native AEAD primitives. No SQLCipher code is
// included. Scope and attribution: NOTICE.md. Per-site provenance:
// docs/btree/mappings/sqlcipher_codec.json.

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sync/atomic"
)

// Codec is the pluggable page-encryption interface. When a non-nil Codec is
// installed on the pager, every file/WAL I/O site routes through it.
// Implementations must be safe for concurrent use: the pager shares one Codec
// across the writer and all readers.
//
// Overhead() bytes are reserved at the end of every page for the codec's
// per-page metadata (IV/nonce, authentication tag, padding). The btree cell
// layout automatically respects this via (page_size - reserve_size).
//
// Encrypt/Decrypt operate on fixed-size page buffers: src is pageSize long,
// dst receives the transformed bytes (also pageSize). pgno is the 1-based
// page number, bound into the authentication tag so shuffling pages is
// detected.
type Codec interface {
	// Overhead returns the number of reserved bytes per page for codec
	// metadata (nonce + tag + padding). Must be constant for the codec's
	// lifetime and a multiple of 16 (AES block size) for alignment.
	Overhead() int

	// Encrypt transforms plaintext src (len == pageSize) into ciphertext
	// in dst, returning a slice of dst with the same length as src.
	// The last Overhead() bytes of dst contain the nonce+tag+padding.
	// pgno is bound into the authentication tag as associated data.
	// s is a caller-owned scratch holding the nonce/AAD buffers; it must
	// not be nil. See aeadScratch for concurrency rules.
	Encrypt(dst, src []byte, pgno uint32, s *aeadScratch) ([]byte, error)

	// Decrypt is the inverse of Encrypt. On tag verification failure it
	// returns an error that wraps ErrPageIntegrity (without modifying dst
	// past any intermediate state). Callers must not use dst on error.
	Decrypt(dst, src []byte, pgno uint32, s *aeadScratch) ([]byte, error)
}

// aeadScratch is a caller-owned, per-call scratch for codec Encrypt/Decrypt.
// It holds the nonce and AAD buffers outside the codec so that they live
// on the caller's heap-allocated parent struct (pager / pcache / wal) and
// don't escape to the heap on every call. Sized for the largest built-in
// cipher: XChaCha20-Poly1305 uses a 24-byte nonce; AAD is always 4 bytes
// but the field is padded to 16 for alignment / future use.
//
// Not safe for concurrent use: each caller (single-writer or per-reader-tx
// pcache) owns one instance. Modeled after SQLCipher's reuse of
// codec_ctx->iv and the EVP_CIPHER_CTX scratch.
type aeadScratch struct {
	aad   [16]byte
	nonce [24]byte
}

// ErrPageIntegrity is the umbrella sentinel returned (wrapped) by every
// codec when a page fails its on-disk integrity check. Both modes report
// the same outer sentinel so callers can match a single value:
//
//	if errors.Is(err, btree.ErrPageIntegrity) { ... }
//
// The wrapped inner detail distinguishes the failure mode:
//
//	"checksum mismatch"            — cksumCodec (XXH3-128 trailer)
//	"AEAD authentication failed"   — aesCodec / chachaCodec (Poly1305 / GCM tag)
//
// Callers that need to switch on the kind without parsing strings can use
// SweepError.Kind from VerifyIntegrity instead.
var ErrPageIntegrity = errors.New("btree: page integrity check failed")

// errCksumMismatch / errAEADAuthFail wrap ErrPageIntegrity at package init
// so the codec hot paths return a constant value with no per-call
