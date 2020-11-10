//go:build !unix

package btree

import "os"

// fileIdentityKey has no portable (device, inode) source on non-unix targets
// (Windows, wasm), so it always reports ok=false and callers fall back to
// lexical-path keying. On those targets quarrydb forces InProcess=true and
// single-process operation anyway (hasMmapShm=false), so the symlink/hardlink
// aliasing this guards against is not the same concern as on unix.
func fileIdentityKey(_ os.FileInfo) (string, bool) {
	return "", false
}

// statIdentity has no portable (device, inode) source on non-unix targets, so
// it always reports ok=false. databaseIsUnmoved then short-circuits to "unmoved"
