/*
Ported from SQLite: corrupt.test
Source: test/corrupt.test

Test scenario:
Tests that the database engine does not crash or segfault when it encounters
a corrupt database file. Tests various corruption scenarios: garbage data
overwriting 256-byte segments, freeblock size corruption, cell-offset array
corruption during balance-deeper, overflow page pointer corruption, and cell
area byte corruption.

Deviations from original:
  - corrupt-1 / corrupt-2: Original creates ~768 rows via SQL string concat plus
    an index and a second table. We create 200 rows with random-length values
    (80-3000 bytes) to produce a multi-page file. Sub-operations per offset are
    reduced from 8 to 4 (open, scan, write, integrity check). Page ref leak check
    (corrupt-2.$tn.8) is skipped (internal implementation detail).
  - corrupt-3 through corrupt-5: Skipped — test sqlite_master rootpage swapping,
    index B-tree type confusion, and sqlite_master column count corruption. None
    of these concepts exist in our key-value API.
  - corrupt-6.1: Our delete uses fragmentation tracking instead of freeblocks,
    so we insert 55 cells then manually create a freeblock via raw byte patching.
    Cell count is 55 (not 63) because our cell format is slightly larger.
    The net effect is the same: a page with a corrupted freeblock size.
  - corrupt-7: Original uses 39 rows which fit on one page in SQLite's format.
    Our cell format is larger (26 vs ~23 bytes), so we use 35 rows instead.
    Key 36 triggers balance-deeper (instead of key 40). Cell-offset array
    corruption logic and fake cell header approach are the same.
  - corrupt-8.1: Overflow pointer offset and change counter corruption offsets
    computed empirically for our page layout. INSERT OR REPLACE maps to Put (upsert).
    secure_delete and auto_vacuum pragmas not applicable.
  - corrupt-8.2: Byte offset 2047 corruption and change counter at offset 24.
    Same offset adjustments as corrupt-8.1.
*/
package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// setupCorruptDB creates a populated multi-page DB with 200 keys having
// random-length values, checkpoints, closes, and returns the path and
// a copy of the clean DB bytes. This is the setup for corrupt-2.
// Port of corrupt-1.1 + corrupt-1.2 (lines 34-56 in corrupt.test)
// Original: Creates ~768 rows with string concat doubling, plus an index
// and a second table (DELETE WHERE rowid%5!=0). We create 200 rows with
// varied sizes to produce a similarly large multi-page file.
func setupCorruptDB(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}

	// CREATE TABLE t1 -> CreateNamespace
	tx, err := db.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	ns, err := tx.CreateNamespace("t1")
	if err != nil {
		t.Fatal(err)
	}

	// INSERT 200 rows with random-length values (80-3000 bytes)
	// DEVIATION: Original creates ~768 rows via SQL string concat. We use
	// 200 rows with random sizes to produce a multi-page file with overflow pages.
	rng := rand.New(rand.NewSource(42))
	for i := 1; i <= 200; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		valSize := 80 + rng.Intn(2921) // 80..3000
		val := make([]byte, valSize)
		rng.Read(val)
		if err := tx.Put(ns, key, val); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Checkpoint to flush WAL to main DB file
	if err := db.Checkpoint(CheckpointFull); err != nil {
		t.Fatal(err)
	}

	// PRAGMA integrity_check (corrupt-1.2)
	if err := db.IntegrityCheck(); err != nil {
		t.Fatalf("integrity check failed on clean DB: %v", err)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Save a backup copy of the clean DB bytes
	template, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Remove WAL/SHM files
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template
}

// Port of corrupt-2.$tn.1-8 (lines 71-118 in corrupt.test)
// Original: For each 256-byte offset in the DB file, overwrite with garbage,
// then run: SELECT count(*) FROM sqlite_master, SELECT count(*) FROM t1,
// SELECT count(*) FROM t1 WHERE x>'abcdef', SELECT count(*) FROM t2,
// CREATE TABLE AS, DROP TABLE, integrity_check, page-ref-leak check.
// DEVIATION: Reduced to 4 sub-operations (open, scan, write, integrity check).
// Page ref leak check (corrupt-2.$tn.8) skipped (internal detail).
func TestSqlite_Corrupt_2_GarbageOverwrite(t *testing.T) {
	path, template := setupCorruptDB(t)

	fsize := len(template)

	// Create junk string matching SQLite's pattern
	junkBase := "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var junk []byte
	for len(junk) < 256 {
		junk = append(junk, junkBase...)
	}
	junk = junk[:256]

	for i := 256; i < fsize-256; i += 256 {
		tn := i / 256
		t.Run(fmt.Sprintf("tn=%d", tn), func(t *testing.T) {
			// Restore clean DB from backup bytes
			corrupted := make([]byte, len(template))
			copy(corrupted, template)

			// Write 256 bytes of garbage at offset i
			copy(corrupted[i:i+256], junk)
			if err := os.WriteFile(path, corrupted, 0644); err != nil {
				t.Fatal(err)
			}

			// Remove WAL/SHM files to force reading from corrupt main file
			_ = os.Remove(path + "-wal")
			_ = os.Remove(path + "-shm")

			// Attempt Open — may fail, that's ok
			db, err := testOpen(t, path, DefaultOptions())
			if err != nil {
				// Open failed — that's a valid response to corruption
				return
			}

			// corrupt-2.$tn.2: catchsql {SELECT count(*) FROM t1}
			// -> scan all keys. Must not panic.
			panicked := catchPanicWithReadTx(db, func(rtx *ReadTx) {
				ns, err := db.getNamespaceLocked("t1")
				if err != nil {
					return
				}
				cur := rtx.NewCursor(ns)
				for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
					// just scan
				}
			})
			if panicked != nil {
				_ = db.Close()
				t.Fatalf("panic during scan at offset %d: %v", i, panicked)
			}

			// corrupt-2.$tn.5: catchsql {CREATE TABLE t3 AS SELECT * FROM t1}
			// -> Put a new key (equivalent of write operation). Must not panic.
			panicked = catchPanicWithWriteTx(db, func(tx *WriteTx) {
				ns, err := db.getNamespaceLocked("t1")
				if err != nil {
					return
				}
				key := binary.BigEndian.AppendUint32(nil, uint32(9999))
				err = tx.Put(ns, key, []byte("test"))
				if err != nil {
					return
				}
			})
			if panicked != nil {
				_ = db.Close()
				t.Fatalf("panic during Put at offset %d: %v", i, panicked)
			}

			// corrupt-2.$tn.7: catchsql {PRAGMA integrity_check}. Must not panic.
			panicked = catchPanic(func() {
				_ = db.IntegrityCheck()
			})
			if panicked != nil {
				_ = db.Close()
				t.Fatalf("panic during IntegrityCheck at offset %d: %v", i, panicked)
			}

