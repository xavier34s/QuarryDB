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

// TestCksum_Reopen_FileStateAuthoritative verifies the simplified Open
// contract: the file's on-disk state determines codec mode regardless of
// Options.Checksum at reopen. A cksum DB always reopens with the codec
// installed; a plain DB always reopens plain. No "mismatch" errors —
// callers can't accidentally upgrade or downgrade an existing DB via
// config drift.
func TestCksum_Reopen_FileStateAuthoritative(t *testing.T) {
	dir := t.TempDir()
	cksPath := filepath.Join(dir, "cksum.db")
	plainPath := filepath.Join(dir, "plain.db")

