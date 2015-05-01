//go:build unix

package btree

import (
	"os"
	"strconv"
	"syscall"
)

// fileIdentityKey derives a process-stable identity key for a file from its
// os.FileInfo, using the (device, inode) pair — the same identity os.SameFile
