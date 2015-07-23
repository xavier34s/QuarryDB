//go:build !unix

package btree

import "os"

// fileIdentityKey has no portable (device, inode) source on non-unix targets
// (Windows, wasm), so it always reports ok=false and callers fall back to
// lexical-path keying. On those targets quarrydb forces InProcess=true and
