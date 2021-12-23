/*
Ported from SQLite: corruptB.test, corruptC.test, corruptD.test, corruptE.test
Sources:

	test/corruptB.test
	test/corruptC.test
	test/corruptD.test
	test/corruptE.test

Test scenario:
Four corruption test files that exercise corruption detection in the B-tree layer:
  - corruptB: Tests B-tree loop detection (circular page references where a page is
    both an ancestor and descendant of itself) and out-of-range page pointers.
  - corruptC: Single-byte corruption at known offsets (firstFreeBlk on page 1,
    overflow page corruption near EOF) and a byte-by-byte fuzzing loop.
  - corruptD: Page header field corruption (firstFreeBlk set to 0xFFFF or near
    page end) to verify no buffer overreads.
  - corruptE: Key ordering corruption -- targeted byte patching to break the
    sorted-key invariant, verifying IntegrityCheck detects out-of-order entries.

Deviations from original:
  - corruptB-1.*: Original uses PRAGMA auto_vacuum=1 which adds pointer-map pages.
    We use auto_vacuum=0 (our only mode). Root page and offsets are computed
    dynamically via ns.RootPage(). Original inserts via SQL doubling; we insert
    directly via Put.
  - corruptB-3.1: OUT_OF_SCOPE -- SQL record header-size corruption. Our B-tree
    stores raw key-value bytes without SQLite's record format.
  - corruptC-1.1, corruptC-2.1 through 2.12, 2.15: OUT_OF_SCOPE -- require
    CREATE INDEX or sqlite_master queries.
  - corruptC-2.2 through 2.11: OUT_OF_SCOPE -- schema-dependent offsets.
  - corruptC-2.13: ADAPTABLE -- firstFreeBlk corruption on page 1.
  - corruptC-2.14: ADAPTABLE -- overflow page corruption near EOF.
  - corruptC-3.*: ADAPTABLE -- simplified byte-by-byte fuzz (single corruption per
    offset, stride every 1 byte). Gated behind !testing.Short().
  - corruptD-1.0: OUT_OF_SCOPE -- requires CREATE INDEX.
  - corruptD-1.1.1, 1.1.2: ADAPTABLE -- firstFreeBlk corruption on namespace root.
  - corruptD-1.2.*, 1.4.*, 1.5.*: OUT_OF_SCOPE -- empty/stub tests in original.
  - corruptE-1.*, 2.*: OUT_OF_SCOPE -- require CREATE INDEX and schema-dependent offsets.
  - corruptE-3.*: ADAPTABLE -- concept-level adaptation. We create our own DB with
    sequential keys, find cell offsets, corrupt key bytes to break ordering, and
    verify IntegrityCheck detects it.
*/
package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --------------------------------------------------------------------------
// Setup helpers for corruptB tests
// --------------------------------------------------------------------------

// setupCorruptBSmall creates a DB with 32 rows of 200-byte random values,
// checkpoints, closes, and returns the path, clean DB bytes, root page number,
// and page size. This corresponds to corruptB-1.1 setup.
func setupCorruptBSmall(t *testing.T) (string, []byte, uint32, int) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 1024})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	rng := rand.New(rand.NewSource(42))
	for i := 1; i <= 32; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := make([]byte, 200)
		rng.Read(val)
		require.NoError(t, tx.Put(ns, key, val))
	}
	rootPage := ns.RootPage()
	require.NoError(t, tx.Commit())

	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.IntegrityCheck())
	require.NoError(t, db.Close())

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Greater(t, info.Size(), int64(9*1024), "DB file should be > 9KB")

	template, err := os.ReadFile(path)
	require.NoError(t, err)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template, rootPage, 1024
}

// setupCorruptBLarge extends a small DB by inserting many more rows to grow the
// tree to 3+ levels. Returns updated template bytes and root page number.
func setupCorruptBLarge(t *testing.T) (string, []byte, uint32, int) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, Options{PageSize: 1024})
	require.NoError(t, err)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// Insert 4096 rows with 200-byte random values to create 3+ level tree
	rng := rand.New(rand.NewSource(99))
	for i := 1; i <= 4096; i++ {
		key := binary.BigEndian.AppendUint32(nil, uint32(i))
		val := make([]byte, 200)
		rng.Read(val)
		require.NoError(t, tx.Put(ns, key, val))
	}
	rootPage := ns.RootPage()
	require.NoError(t, tx.Commit())

	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.IntegrityCheck())
	require.NoError(t, db.Close())

	template, err := os.ReadFile(path)
	require.NoError(t, err)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template, rootPage, 1024
}

// pageOffset returns the byte offset within the DB file for the start of a
// page's B-tree header. For page 1, this accounts for the 100-byte DB header.
func pageOffset(pgno uint32, pageSize int) int {
	off := int(pgno-1) * pageSize
	if pgno == 1 {
		off += dbHeaderSize // 100
	}
	return off
}

// writeUint32At writes a big-endian uint32 at the specified absolute offset.
func writeUint32At(data []byte, absOff int, val uint32) {
	binary.BigEndian.PutUint32(data[absOff:absOff+4], val)
}

// readUint32At reads a big-endian uint32 at the specified absolute offset.
func readUint32At(data []byte, absOff int) uint32 {
	return binary.BigEndian.Uint32(data[absOff : absOff+4])
}

// readUint16At reads a big-endian uint16 at the specified absolute offset.
func readUint16At(data []byte, absOff int) uint16 {
	return binary.BigEndian.Uint16(data[absOff : absOff+2])
}

// isInteriorPage checks if the page type byte indicates an interior page.
func isInteriorPage(data []byte, hdrOff int) bool {
	pt := data[hdrOff]
	return pt == pageTypeIntIdx || pt == pageTypeIntTbl
}

// scanNamespaceCatchPanic opens DB, scans namespace "t1", and returns whether
// any operation panicked or timed out. The DB is closed before returning.
// A 5-second timeout is used to detect infinite loops from circular page refs.
func scanNamespaceCatchPanic(path string, pageSize uint32) (panicked any, scanErr error) {
	type result struct {
		panicked any
		scanErr  error
	}
	ch := make(chan result, 1)

	go func() {
		db, err := Open(path, Options{PageSize: pageSize})
		if err != nil {
			ch <- result{nil, err}
			return
		}

		p := catchPanicWithReadTx(db, func(rtx *ReadTx) {
			ns, err := db.getNamespaceLocked("t1")
			if err != nil {
				return
			}
			cur := rtx.NewCursor(ns)
			count := 0
			for err := cur.First(); err == nil && cur.Valid(); err = cur.Next() {
				count++
				// Safety valve: if we iterate more than 100000 cells, something is wrong
				// (our test DBs have at most ~4096 keys)
				if count > 100000 {
					break
				}
			}
		})
		_ = db.Close()
		ch <- result{p, nil}
	}()

	select {
	case r := <-ch:
		return r.panicked, r.scanErr
	case <-time.After(5 * time.Second):
		// Infinite loop detected -- the corruption caused an undetected cycle.
		// This is a real implementation bug (missing loop detection), but we
		// report it as a test finding rather than hanging the test suite.
		return fmt.Errorf("TIMEOUT: scan did not complete in 5s (likely infinite loop from circular page reference)"), nil
	}
}

// corruptAndCheckIntegrity is a helper that opens a corrupt DB and runs
// IntegrityCheck with a timeout to avoid infinite loops from circular refs.
func corruptAndCheckIntegrity(path string, pageSize uint32) (panicked any, integrityErr error) {
	type result struct {
		panicked     any
		integrityErr error
	}
	ch := make(chan result, 1)

	go func() {
		db, err := Open(path, Options{PageSize: pageSize})
		if err != nil {
			ch <- result{nil, err}
			return
		}
		p := catchPanic(func() {
			integrityErr = db.IntegrityCheck()
		})
		_ = db.Close()
		ch <- result{p, integrityErr}
	}()

	select {
	case r := <-ch:
		return r.panicked, r.integrityErr
	case <-time.After(5 * time.Second):
		return fmt.Errorf("TIMEOUT: IntegrityCheck did not complete in 5s (likely infinite loop)"), nil
	}
}

// --------------------------------------------------------------------------
// corruptB: Loop detection tests
// --------------------------------------------------------------------------

// Port of corruptB-1.1 + corruptB-1.2 (lines 38-51 in corruptB.test)
// Original: Insert 32 rows with randomblob(200) via doubling, verify file > 9KB,
// integrity check passes.
func TestSqlite_CorruptB_1_1_Setup(t *testing.T) {
	_, _, _, _ = setupCorruptBSmall(t)
	// Setup function already asserts file size > 9KB and integrity check passes.
}

// Port of corruptB-1.3.1 + corruptB-1.3.2 (lines 57-65 in corruptB.test)
// Original: Set the right-child pointer of the B-tree root page to refer to the
// root page itself, creating a loop. Open DB, SELECT * FROM t1 -> malformed.
// DEVIATION: auto_vacuum=0 (vs original auto_vacuum=1). Root page and offsets
// computed dynamically.
func TestSqlite_CorruptB_1_3(t *testing.T) {
	path, template, rootPgno, pageSize := setupCorruptBSmall(t)
	hdrOff := pageOffset(rootPgno, pageSize)

	// Verify root is an interior page (needed for right-child pointer)
	if !isInteriorPage(template, hdrOff) {
		t.Skip("root page is not interior (tree not deep enough)")
	}

	// Corrupt: set rightChild of root = root (self-loop)
	data := make([]byte, len(template))
	copy(data, template)
	writeUint32At(data, hdrOff+8, rootPgno)
