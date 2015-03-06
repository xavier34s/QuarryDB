//go:build js && wasm

package btree

import "os"

// Under wasm, the default OS funcs installed in osfuncs_vfs.go point at
// os.OpenFile / os.Remove / f.Sync — which on GOOS=js return ENOSYS
// rather than panicking, producing a silent-wrong code path if the user
// forgets to call quarrydb.SetVFS.
