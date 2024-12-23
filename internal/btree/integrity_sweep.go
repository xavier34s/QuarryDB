package btree

import (
	"context"
	"encoding/binary"
	"fmt"

	"github.com/zeebo/xxh3"
)

// IntegrityErrorKind discriminates per-page failure modes returned by
// VerifyIntegrity.
type IntegrityErrorKind int

const (
	IntegrityKindUnknown      IntegrityErrorKind = 0
	IntegrityChecksumMismatch IntegrityErrorKind = 1 // cksum codec
	IntegrityAEADAuthFail     IntegrityErrorKind = 2 // AES-GCM / ChaCha-Poly1305
)

// IntegrityMode is the codec mode currently installed on a DB.
type IntegrityMode int

const (
	IntegrityNone     IntegrityMode = 0
	IntegrityChecksum IntegrityMode = 1
	IntegrityAEAD     IntegrityMode = 2
)

// SweepError describes a single page that failed integrity verification.
type SweepError struct {
	PageNo uint32
	Kind   IntegrityErrorKind
	Inner  error
}

// SweepResult is the outcome of VerifyIntegrity.
type SweepResult struct {
	Mode   IntegrityMode
	Pages  int
	Errors []SweepError
}

// IntegrityMode returns the codec mode currently installed on the DB.
// Plain DBs (no codec) report IntegrityNone.
func (db *DB) IntegrityMode() IntegrityMode {
	if db.pager.codec == nil {
		return IntegrityNone
	}
	if _, ok := db.pager.codec.(*cksumCodec); ok {
		return IntegrityChecksum
	}
	return IntegrityAEAD
}

// CksumCodec returns the active *cksumCodec if one is installed, else nil.
// Used by quarrydb wrappers to expose the runtime PRAGMA-equivalent toggle
// (SetVerifyOnRead). No-op for AEAD codecs.
func (db *DB) CksumCodec() *cksumCodec {
	if c, ok := db.pager.codec.(*cksumCodec); ok {
		return c
	}
	return nil
}

// VerifyIntegrity walks every page in the database (1..DatabaseSize) and
// verifies the per-page integrity tag. For checksum-mode DBs this re-hashes
// the trailer and compares it; for AEAD-mode DBs it attempts a decrypt
// (the AEAD tag IS the integrity tag).
//
// Read-only operation that opens its own internal read transaction.
