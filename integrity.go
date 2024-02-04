package quarrydb

import (
	"context"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// Page-level integrity is enabled automatically for non-encrypted databases:
// every page carries an XXH3-128 trailer (16 bytes) that is verified on read.
// Encrypted databases derive integrity from the cipher's AEAD authentication
// tag instead. There is no opt-out — the cost is <1% on writes and effectively
// zero on reads.
//
// File state is authoritative on reopen: existing plain databases stay plain,
// existing checksum databases auto-install the codec regardless of caller
// configuration. Conceptually mirrors SQLite's cksumvfs extension
// (https://sqlite.org/cksumvfs.html), generalized to also surface AEAD
// authentication failures via VerifyIntegrity / IntegrityMode.

// IntegrityErrorKind discriminates per-page failure types.
type IntegrityErrorKind int

const (
	// IntegrityKindUnknown is reserved.
	IntegrityKindUnknown IntegrityErrorKind = IntegrityErrorKind(btree.IntegrityKindUnknown)
	// IntegrityChecksumMismatch indicates an XXH3-128 trailer mismatch
	// (cksum mode).
	IntegrityChecksumMismatch IntegrityErrorKind = IntegrityErrorKind(btree.IntegrityChecksumMismatch)
	// IntegrityAEADAuthFail indicates an AEAD auth-tag failure (AES-GCM
	// or ChaCha20-Poly1305 mode).
	IntegrityAEADAuthFail IntegrityErrorKind = IntegrityErrorKind(btree.IntegrityAEADAuthFail)
)

// IntegrityError describes a single per-page verification failure.
type IntegrityError struct {
	PageNo uint32
	Kind   IntegrityErrorKind
	Inner  error
}
