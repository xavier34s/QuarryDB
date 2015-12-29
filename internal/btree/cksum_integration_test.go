package btree

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCksum_OpenCreate_SetsReservedSpace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	opts := DefaultOptions()
	opts.Checksum = true
	db, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := db.pager.header.ReservedSpace; got != 16 {
		t.Fatalf("ReservedSpace = %d, want 16", got)
	}
	var zero [SaltLen]byte
	if db.pager.header.Salt != zero {
		t.Fatalf("Salt should be zero in checksum-only mode, got %x", db.pager.header.Salt)
	}
	_ = db.Close()
}

