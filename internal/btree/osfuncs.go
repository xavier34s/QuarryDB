//go:build !vfs && !(js && wasm)

package btree

import "os"

// fileHandle is *os.File in production — zero interface overhead.
type fileHandle = *os.File

