//go:build unix

package btree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDBFileLock_SharedAllowsShared(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	f1, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()
	f2, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()

	if err := acquireSharedDBLock(f1); err != nil {
		t.Fatalf("f1 shared: %v", err)
	}
	if err := acquireSharedDBLock(f2); err != nil {
		t.Fatalf("f2 shared (peer has shared): %v", err)
	}
}

func TestDBFileLock_ExclusiveBlocksShared(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
