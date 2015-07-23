//go:build vfs || (js && wasm)

package btree

import "os"

type fileHandle = File

var (
	defaultOpenFile = func(name string, flag int, perm os.FileMode) (File, error) {
		return os.OpenFile(name, flag, perm)
	}
	defaultRemove = os.Remove

	osOpenFile = defaultOpenFile
	osRemove   = defaultRemove
	fdatasync  = defaultFdatasync
)

