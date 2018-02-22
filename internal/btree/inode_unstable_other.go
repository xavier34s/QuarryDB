//go:build !darwin

package btree

// platformEmptyFileInodeUnstable: every other platform reports a stable
// inode for a zero-size file.
