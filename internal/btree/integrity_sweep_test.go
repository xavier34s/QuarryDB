package btree

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// loadDB creates a test database at path, writes 50 entries into namespace
// "x", checkpoints to flush WAL into the main DB file, and closes. Used as
// a setup for sweep tests.
//
// Calls resetPageBufferPool() so that running this in a suite alongside
// other tests that opened with a different page size does not produce
// ErrPageBufferPoolSizeMismatch on Open.
func setupSweepDB(t *testing.T, path string, opts Options) {
	t.Helper()
	resetPageBufferPool()
	db, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	wtx, err := db.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	ns, err := wtx.CreateNamespace("x")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		k := []byte{byte(i)}
		v := bytes.Repeat([]byte{byte(i)}, 100)
		if err := wtx.Put(ns, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := wtx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Checkpoint(CheckpointFull); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyIntegrity_Cksum_AllGood(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db")
	opts := DefaultOptions()
	opts.Checksum = true
	opts.InProcess = true
	setupSweepDB(t, path, opts)

	db, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rep, err := db.VerifyIntegrity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != IntegrityChecksum {
		t.Fatalf("Mode = %v, want IntegrityChecksum", rep.Mode)
	}
	if rep.Pages == 0 {
