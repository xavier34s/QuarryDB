package btree

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func tmpEncryptedFile(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, name)
}

// encTestSetup resets the global page buffer pool so this test can Open a
// database with its own PageSize without conflicting with a prior test's
// configuration. Uses a Cleanup to reset again at teardown for hygiene.
func encTestSetup(t testing.TB) {
	t.Helper()
	resetPageBufferPool()
}

func TestOpen_KeyRoundTrip(t *testing.T) {
	encTestSetup(t)
	path := tmpEncryptedFile(t, "enc.db")
	opts := DefaultOptions()
	opts.Key = []byte("correct horse battery staple")
	opts.KDFIterations = 1000
	opts.InProcess = true

	db, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open (create): %v", err)
	}
	wtx, err := db.BeginWrite()
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	ns, err := wtx.CreateNamespace("default")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}
	if err := wtx.Put(ns, []byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := wtx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := db.Checkpoint(CheckpointFull); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen with correct key.
	db2, err := Open(path, opts)
	if err != nil {
		t.Fatalf("Open (reopen): %v", err)
	}
	defer db2.Close()
	rtx, err := db2.BeginRead()
	if err != nil {
		t.Fatalf("BeginRead: %v", err)
	}
	defer rtx.Rollback()
	ns2, err := db2.GetNamespace("default")
	if err != nil {
		t.Fatalf("GetNamespace: %v", err)
	}
	val, err := rtx.Get(ns2, []byte("k1"))
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
