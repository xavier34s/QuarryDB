//go:build !((linux || darwin) && (amd64 || arm64))

package btree

// dbMmap is a no-op on platforms without mmap support.
type dbMmap struct{}

