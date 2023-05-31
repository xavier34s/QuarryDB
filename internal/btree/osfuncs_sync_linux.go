//go:build !vfs && linux

package btree

import (
	"os"
	"syscall"
)

