package btree

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// TestDiagnoseCrashCorruption opens a corrupted DB and examines its structure.
func TestDiagnoseCrashCorruption(t *testing.T) {
	srcDB := "/tmp/crash-debug/iter-000009/store.db"
	if _, err := os.Stat(srcDB); err != nil {
		t.Skip("No corrupted DB at", srcDB)
	}

	// Copy the DB to a temp dir so we don't modify the original
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "store.db")
	data, err := os.ReadFile(srcDB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, data, 0666); err != nil {
		t.Fatal(err)
	}
	// Also copy WAL if exists
	srcWAL := srcDB + "-wal"
	if walData, err := os.ReadFile(srcWAL); err == nil {
		os.WriteFile(dbPath+"-wal", walData, 0666)
	}

	pageSize := 4096
	t.Logf("DB size: %d bytes (%d pages at %d)", len(data), len(data)/pageSize, pageSize)

	// Read and log the DB header
	var hdr dbHeader
	if err := hdr.deserialize(data[:dbHeaderSize]); err != nil {
		t.Fatalf("Header deserialize: %v", err)
	}
	t.Logf("Header: PageSize=%d DatabaseSize=%d FirstFreelistPg=%d TotalFreelistPgs=%d FCC=%d SC=%d",
		hdr.PageSize, hdr.DatabaseSize, hdr.FirstFreelistPg, hdr.TotalFreelistPgs,
		hdr.FileChangeCount, hdr.SchemaCookie)

	// Open the DB
	db, err := testOpen(t, dbPath, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer db.Close()

	// Run IntegrityCheck
	t.Log("Running IntegrityCheck...")
	if err := db.IntegrityCheckN(100); err != nil {
		t.Logf("IntegrityCheck FAILED:\n%v", err)
	} else {
		t.Log("IntegrityCheck PASSED")
	}

	// Get docs namespace
	docsNs, err := db.GetNamespace("docs")
	if err != nil {
		t.Fatalf("GetNamespace 'docs': %v", err)
	}
	t.Logf("docs namespace rootPage=%d", docsNs.RootPage())

	maxFrame, slot, err := db.pager.beginRead()
	if err != nil {
		t.Fatalf("beginRead: %v", err)
	}
	defer db.pager.endRead(slot)
	t.Logf("Read snapshot: maxFrame=%d", maxFrame)

	// Create a read-only btree for the docs namespace
	bt := &btree{
		pager:       db.pager,
		rootPage:    docsNs.RootPage(),
		walMaxFrame: maxFrame,
		writable:    false,
	}

	// Try to read the specific corrupted key
	t.Log("--- Reading corrupted key 'doc-004796' ---")
	val, err := bt.Get([]byte("doc-004796"))
	if err != nil {
		t.Logf("  Get error: %v", err)
	} else {
