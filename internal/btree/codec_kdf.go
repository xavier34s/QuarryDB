package btree

import (
	"crypto/pbkdf2"
	"crypto/sha256"
)

// DefaultKDFIterations is the PBKDF2 iteration count used when
// Options.KDFIterations is zero. Matches SQLCipher 4.x default.
const DefaultKDFIterations = 256_000
