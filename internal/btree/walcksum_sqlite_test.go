/*
Ported from SQLite: walcksum.test
Source: test/walcksum.test

Test scenario:
Tests WAL checksum correctness. The original file covers endian-specific checksum
computation and verification, recovery of WAL files with non-native checksums,
correct checksum continuation when appending to a recovered WAL, and WAL checksum
integrity across savepoint rollbacks.

Groups 2-5 test WAL correctness after savepoint rollbacks: the key behavior is
that WAL frames written after a savepoint rollback have correct checksums and
can be recovered by a fresh process after a crash.

Deviations from original:
  - walcksum-1.$endian.1: Adapted. Original uses journal mode then switches to WAL;
    our system is always WAL. Original copies files with forcecopy and checks exact sizes;
    we use rawClose and check WAL exists with size > 0.
  - walcksum-1.$endian.2.$f: Adapted. Original verifies checksums with both big and little
    endian; our system only uses big-endian checksums (walMagic = 0x42540601).
  - walcksum-1.$endian.3-7, 9: Skipped. Endian-switching of WAL checksums is not supported
    (our implementation uses fixed big-endian checksums with a different magic number).
  - walcksum-1.$endian.8: Adapted. Original tests that after checkpoint, new frames use
    native byte order. We verify that after checkpoint, new frame checksums are correct.
  - walcksum-2.1: Adapted. INSERT...SELECT doubling pattern done manually with cursor read
  - new unique key inserts. randomblob(800) mapped to 800-byte random values.
  - walcksum-3.0 through 3.2, 1.3: Adapted. Text column value combined with key as needed.
    NULL blob mapped to empty []byte{}. "forcecopy + second connection" mapped to rawClose +
    openDBNoCleanup pattern (but using Open with PageSize: 1024).
  - walcksum-4.0 through 4.3: Adapted. Same as group 3 but with outer savepoint pattern.
    SAVEPOINT one at transaction boundary mapped to BeginWrite + Savepoint.
  - walcksum-5.0 through 5.3: Adapted. Post-checkpoint savepoint rollback pattern.
*/
package btree

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// verifyWALFrameChecksums reads the WAL file at walPath, parses its header and frames,
// and verifies that each frame's cumulative checksum is correct.
// Returns the number of valid frames found.
func verifyWALFrameChecksums(t *testing.T, walPath string, pageSize uint32) int {
	t.Helper()

	data, err := os.ReadFile(walPath)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), walHeaderSize, "WAL file too small for header")

	// Parse WAL header
	var hdr walHeader
	require.NoError(t, hdr.deserialize(data[0:walHeaderSize]))
	require.Equal(t, pageSize, hdr.pageSize, "WAL header page size mismatch")

	// Initialize checksum from header (first 24 bytes)
	s1, s2 := walChecksum(data[0:24], 0, 0)

	frameSize := int(walFrameSize) + int(pageSize)
	offset := walHeaderSize
	validFrames := 0

	for offset+frameSize <= len(data) {
		frameHeader := data[offset : offset+walFrameSize]

		// Verify salt matches header
		frameSalt1 := binary.BigEndian.Uint32(frameHeader[8:12])
		frameSalt2 := binary.BigEndian.Uint32(frameHeader[12:16])
		if frameSalt1 != hdr.salt1 || frameSalt2 != hdr.salt2 {
			break
		}

		// Compute expected checksum: frame header first 8 bytes + page data
		pageData := data[offset+walFrameSize : offset+frameSize]
		cs1, cs2 := walFrameChecksum(frameHeader[0:8], pageData, s1, s2)

		// Read stored checksum
		storedCS1 := binary.BigEndian.Uint32(frameHeader[16:20])
		storedCS2 := binary.BigEndian.Uint32(frameHeader[20:24])

		if cs1 != storedCS1 || cs2 != storedCS2 {
			break
		}

		s1, s2 = cs1, cs2
		validFrames++
		offset += frameSize
	}

	return validFrames
}

// verifyWALFrameChecksumAt verifies the checksum of a specific frame (1-based) in
// the WAL file. Returns true if the checksum is valid.
func verifyWALFrameChecksumAt(t *testing.T, walPath string, pageSize uint32, frameNum int) bool {
	t.Helper()

	data, err := os.ReadFile(walPath)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(data), walHeaderSize, "WAL file too small for header")

	// Parse WAL header
	var hdr walHeader
	if err := hdr.deserialize(data[0:walHeaderSize]); err != nil {
		return false
	}

	// Initialize checksum from header (first 24 bytes)
	s1, s2 := walChecksum(data[0:24], 0, 0)

	frameSize := int(walFrameSize) + int(pageSize)
	offset := walHeaderSize

	for f := 1; f <= frameNum; f++ {
		if offset+frameSize > len(data) {
			return false
		}

		frameHeader := data[offset : offset+walFrameSize]

		// Verify salt matches header
		frameSalt1 := binary.BigEndian.Uint32(frameHeader[8:12])
		frameSalt2 := binary.BigEndian.Uint32(frameHeader[12:16])
		if frameSalt1 != hdr.salt1 || frameSalt2 != hdr.salt2 {
			return false
		}

		// Compute expected checksum: frame header first 8 bytes + page data
		pageData := data[offset+walFrameSize : offset+frameSize]
		cs1, cs2 := walFrameChecksum(frameHeader[0:8], pageData, s1, s2)

		// Read stored checksum
		storedCS1 := binary.BigEndian.Uint32(frameHeader[16:20])
		storedCS2 := binary.BigEndian.Uint32(frameHeader[20:24])

		if f == frameNum {
			return cs1 == storedCS1 && cs2 == storedCS2
		}

		if cs1 != storedCS1 || cs2 != storedCS2 {
			return false
		}

		s1, s2 = cs1, cs2
		offset += frameSize
	}

	return false
}

// Port of walcksum-1.$endian.1 (lines 152-178 in walcksum.test)
// Original: Creates a DB with page_size=1024, inserts data first in journal mode
// then switches to WAL and inserts more data. Copies DB+WAL and verifies sizes.
// DEVIATION: Our system is always WAL mode; no journal-to-WAL transition.
// We insert all data directly, then rawClose to leave WAL on disk.

// Port of walcksum-1.$endian.2.$f (lines 183-187 in walcksum.test)
// Original: Verifies that all 6 frames in the WAL have valid checksums computed
// with native byte order.
// DEVIATION: Our checksums are always big-endian. We verify each frame's checksum.

// Port of walcksum-1.$endian.8 (lines 263-275 in walcksum.test)
// Original: Checkpoint, insert, verify new frame checksums are correct, and that
// old frames beyond the new write have stale (invalid) checksums.
// DEVIATION: No endian dimension. We just verify correct checksum behavior
// after checkpoint resets the WAL.

// walcksum-1.$endian.3-7, 9: SKIPPED
// Reason: Endian-switching of WAL checksums not supported. Our implementation
// uses fixed big-endian checksums (walMagic = 0x42540601).

func TestSqlite_WALCksum_1(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	walPath := dbPath + "-wal"

	// --- walcksum-1.$endian.1 (lines 152-178) ---
	// Original: Create DB, insert data, switch to WAL, insert more, copy, verify sizes.
	// Adapted: Create DB (always WAL), insert data, rawClose, verify WAL exists.
	t.Run("walcksum-1.1", func(t *testing.T) {
		db, err := testOpen(t, dbPath, Options{PageSize: 1024})
		require.NoError(t, err)

		// CREATE TABLE t1(a PRIMARY KEY, b)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		_, err = tx.CreateNamespace("t1")
		require.NoError(t, err)
		require.NoError(t, tx.Commit())

		// DEVIATION: Original inserts 4 rows in journal mode, then 3 in WAL mode.
		// We insert all 7 in WAL mode since our system is always WAL.

		// INSERT INTO t1 VALUES(1, 'one'), (2, 'two'), (3, 'three'), (5, 'five')
		tx, err = db.BeginWrite()
		require.NoError(t, err)
		ns, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		require.NoError(t, tx.Put(ns, intKey(1), []byte("one")))
		require.NoError(t, tx.Put(ns, intKey(2), []byte("two")))
		require.NoError(t, tx.Put(ns, intKey(3), []byte("three")))
		require.NoError(t, tx.Put(ns, intKey(5), []byte("five")))
		require.NoError(t, tx.Commit())

		// INSERT INTO t1 VALUES(8, 'eight'), (13, 'thirteen'), (21, 'twentyone')
		tx, err = db.BeginWrite()
		require.NoError(t, err)
		ns, err = db.getNamespaceLocked("t1")
		require.NoError(t, err)
		require.NoError(t, tx.Put(ns, intKey(8), []byte("eight")))
		require.NoError(t, tx.Put(ns, intKey(13), []byte("thirteen")))
		require.NoError(t, tx.Put(ns, intKey(21), []byte("twentyone")))
		require.NoError(t, tx.Commit())

		// rawClose to simulate crash (leave WAL on disk)
		rawClose(db)

		// Verify WAL file exists and has size > 0
		info, err := os.Stat(walPath)
		require.NoError(t, err, "WAL file should exist after rawClose")
		assert.Greater(t, info.Size(), int64(0), "WAL file should have content")
	})

	// --- walcksum-1.$endian.2.$f (lines 183-187) ---
	// Original: Verify all 6 frames have valid checksums with native byte order.
	// Adapted: Verify all WAL frames have valid big-endian checksums.
	t.Run("walcksum-1.2", func(t *testing.T) {
		validFrames := verifyWALFrameChecksums(t, walPath, 1024)
		assert.Greater(t, validFrames, 0, "WAL should have at least one valid frame")
		t.Logf("Verified %d valid WAL frames", validFrames)

		// Verify each frame individually
		for f := 1; f <= validFrames; f++ {
			t.Run(fmt.Sprintf("f=%d", f), func(t *testing.T) {
				ok := verifyWALFrameChecksumAt(t, walPath, 1024, f)
				assert.True(t, ok, "frame %d checksum should be valid", f)
			})
		}
	})

	// --- walcksum-1.$endian.8 (lines 263-275) ---
	// Original: Checkpoint, insert one row, verify all frames have valid checksums.
	// FULL checkpoint preserves the WAL (no reset), so all frames remain valid.
	t.Run("walcksum-1.8", func(t *testing.T) {
		// Reopen DB (recovers from WAL)
		db, err := testOpen(t, dbPath, Options{PageSize: 1024})
		require.NoError(t, err)

		// PRAGMA wal_checkpoint (FULL mode preserves WAL)
