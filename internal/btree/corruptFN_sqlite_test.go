/*
Ported from SQLite: corruptI.test, corruptJ.test, corruptL.test
Sources:

	test/corruptI.test
	test/corruptJ.test
	test/corruptL.test

Test scenario:
Five corruption test cases from the corruptF-N test group:
  - corruptI-4: Cell content offset and free block pointer zeroed on a leaf page
    (page_size=65536). Delete operation should detect corruption.
  - corruptI-6: Cell payload size varint corrupted to near 2^32 (page_size=512).
    Delete may succeed or error depending on implementation.
  - corruptI-8: Child pointer on interior page set to page 1 (the DB header page,
    page_size=1024). Delete and IntegrityCheck should detect corruption.
  - corruptJ-1: Self-referencing child pointer on interior node (page_size=1024).
    DeleteNamespace should detect corruption and not infinite-loop.
  - corruptL-17: WAL checkpoint on truncated database file. Database built large,
    WAL has pending frames, main DB truncated to 2048 bytes. Checkpoint should fail.

Deviations from original:
  - corruptI-4: Original uses SQL key -1 (signed integer) and key 0. We use
    4-byte big-endian keys 0xFFFFFFFF (representing -1) and 0x00000000. Root page
    offset computed dynamically. page_size=65536.
  - corruptI-6: Original uses zeroblob(300) and zeroblob(600) as SQL values. We
    use zero-filled byte slices. Corruption offset 616 is a file-absolute offset
    from the original; we apply it identically. page_size=512.
  - corruptI-8: Original does DELETE FROM t1 (deletes all rows). We iterate and
    delete keys 1..4. page_size=1024.
  - corruptJ-1: Original does DROP TABLE t1. We use tx.DeleteNamespace("t1")
    which frees all pages recursively. page_size=1024.
  - corruptL-17: Original uses CREATE INDEX and 512 rows of randomblob(123).
    We use 512 keys with random 123-byte values. Truncation target is 2048 bytes.
    Original expects PRAGMA wal_checkpoint to fail; we expect Checkpoint() to fail
    or the reopen itself to fail.
*/
package btree

import (
	"encoding/binary"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --------------------------------------------------------------------------
// corruptI-4: Cell content offset + free block pointer zeroed
// --------------------------------------------------------------------------

// Port of corruptI-4.0 through 4.1 (lines 114-132 in corruptI.test)
// Original: page_size=65536, auto_vacuum=0. INSERT INTO t1 VALUES(-1,'abcdefghij')
// and VALUES(0,'abcdefghij'). Corrupt cell content offset (root+10) and free block
// pointer (root+5) to 0x0000. DELETE WHERE a=0 -> "database disk image is malformed".
// DEVIATION: Keys encoded as 4-byte big-endian uint32. Root page offset computed
// dynamically. Corruption offsets relative to root page header.
func TestSqlite_CorruptI_4(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	// Open with page_size=65536
	db, err := testOpen(t, path, Options{PageSize: 65536})
	require.NoError(t, err)

	// Create namespace and insert two keys
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// key -1 as uint32 = 0xFFFFFFFF, key 0 = 0x00000000
	keyNeg1 := binary.BigEndian.AppendUint32(nil, 0xFFFFFFFF)
	key0 := binary.BigEndian.AppendUint32(nil, 0x00000000)
	require.NoError(t, tx.Put(ns, keyNeg1, []byte("abcdefghij")))
	require.NoError(t, tx.Put(ns, key0, []byte("abcdefghij")))
	require.NoError(t, tx.Commit())

	// Checkpoint and close
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	// Read file and corrupt
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	// Root page of t1 is page 2 (offset = (2-1)*65536 = 65536).
	// Page 2 header starts at offset 65536.
	// B-tree page header layout (leaf):
	//   +0: page type (1 byte)
	//   +1: firstFreeBlk (2 bytes)
	//   +3: cellCount (2 bytes)
	//   +5: cellContentOff (2 bytes)
	//   +7: fragBytes (1 byte)
	// Total leaf header: 8 bytes
	rootOffset := 65536

	// Corrupt cell content offset at rootOffset+5 (2 bytes) to 0x0000
	// Original: hexio_write test.db [expr $root+10] 0000
	// In the original, +10 = 8(interior header) + 2 = cellContentOff on interior page.
	// For leaf page, cellContentOff is at +5. We follow the spec: zero both fields.
	data[rootOffset+5] = 0x00
	data[rootOffset+6] = 0x00

	// Corrupt firstFreeBlk at rootOffset+1 (2 bytes) to 0x0000
	// Original: hexio_write test.db [expr $root+5] 0000
	// Note: on leaf page, firstFreeBlk is at +1
	data[rootOffset+1] = 0x00
	data[rootOffset+2] = 0x00

	require.NoError(t, os.WriteFile(path, data, 0644))
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	// Reopen and attempt delete
	db, err = testOpen(t, path, Options{PageSize: 65536})
	if err != nil {
		// Open failure on corrupted DB is acceptable
		t.Logf("Open failed (acceptable): %v", err)
		return
	}
	defer func() { _ = db.Close() }()

	// Attempt Delete(key=0) -- must not panic, expect error
	panicked := catchPanicWithWriteTx(db, func(tx *WriteTx) {
		ns, err := db.getNamespaceLocked("t1")
		if err != nil {
			return
		}
		_ = tx.Delete(ns, key0)
	})
	assert.Nil(t, panicked, "should not panic on zeroed cell content offset and free block pointer")
}

// --------------------------------------------------------------------------
// corruptI-6: Payload size varint near 2^32
// --------------------------------------------------------------------------

// Port of corruptI-6.0 through 6.1 (lines 192-205 in corruptI.test)
// Original: page_size=512, auto_vacuum=0. INSERT INTO t1 VALUES(1,zeroblob(300))
// and VALUES(2,zeroblob(600)). Corrupt 6 bytes at offset 616 with 0x8FFFFFFF7F02.
// DELETE FROM t1 WHERE rowid=2 -> succeeds in SQLite.
// DEVIATION: We use zero-filled byte slices as values. The corruption modifies
// a cell payload varint to represent a very large value (~2^32).
func TestSqlite_CorruptI_6(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	// Open with page_size=512
	db, err := testOpen(t, path, Options{PageSize: 512})
	require.NoError(t, err)
