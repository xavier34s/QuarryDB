package btree

import (
	"crypto/pbkdf2"
	"crypto/sha256"
)

// DefaultKDFIterations is the PBKDF2 iteration count used when
// Options.KDFIterations is zero. Matches SQLCipher 4.x default.
const DefaultKDFIterations = 256_000

// KeyLen is the derived AES-256 key length in bytes.
const KeyLen = 32

// SaltLen is the KDF salt length in bytes. Stored in the dbHeader.
const SaltLen = 16

