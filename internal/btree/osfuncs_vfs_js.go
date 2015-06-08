//go:build js && wasm

package btree

import "os"

// Under wasm, the default OS funcs installed in osfuncs_vfs.go point at
// os.OpenFile / os.Remove / f.Sync — which on GOOS=js return ENOSYS
// rather than panicking, producing a silent-wrong code path if the user
// forgets to call quarrydb.SetVFS.
//
// This init runs after osfuncs_vfs.go's var block (Go initializes package
// vars before running init functions; init order within a package follows
