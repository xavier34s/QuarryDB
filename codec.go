package quarrydb

import "github.com/xavier34s/QuarryDB/v2/internal/btree"

// Codec is the pluggable page-encryption interface. Implement this to
// provide a custom AEAD (HSM-backed, external key management, or any
// authenticated cipher not offered by the built-in CipherType values).
//
// The pager installs one Codec per DB and routes every file / WAL I/O
// site through it. Implementations must be safe for concurrent use:
// a single Codec serves the writer and all reader goroutines.
//
// Overhead() bytes are reserved at the end of every page for codec
// metadata (nonce, tag, any padding). The btree cell layout automatically
// respects this via (page_size - reserve_size). Must be constant for the
// codec's lifetime and a multiple of 16 (AES block size) for alignment.
//
// Encrypt/Decrypt operate on full-page buffers. src and dst are both
// exactly pageSize; dst must not alias src. The 1-based page number pgno
// is bound into the authentication tag as associated data so that moving
// a page to a different file offset invalidates its MAC.
type Codec = btree.Codec

// CipherType selects a built-in AEAD. See the individual constants for
// trade-offs.
type CipherType = btree.CipherType

// CipherAES256GCM is AES-256 in Galois/Counter Mode. Default choice;
