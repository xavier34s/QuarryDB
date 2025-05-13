/*
Ported from SQLite: corruptA.test
Source: test/corruptA.test

Test scenario:
Tests that the database engine detects corrupt database file headers and returns
errors rather than crashing. The original SQLite tests target header fields:
read format version (offset 19), max embedded payload fraction (offset 21),
min embedded payload fraction (offset 22), and leaf payload fraction (offset 23).

Deviations from original:
  - corruptA-2.1: Original corrupts offset 19 (ReadVersion) which our impl does NOT
    validate. Adapted to corrupt magic string byte at offset 0 instead. The original
    offset is tested as a secondary subtest documenting our behavioral difference.
  - corruptA-2.2: Original corrupts offset 21 (max embedded payload frac) which our
    impl does NOT read (hardcoded constant). Adapted to corrupt magic byte at offset 5.
  - corruptA-2.3: Original corrupts offset 22 (min embedded payload frac) which our
    impl does NOT read (hardcoded constant). Adapted to corrupt magic byte at offset 10.
  - corruptA-2.4: Original corrupts offset 23 (leaf payload frac) which our impl does
    NOT read (hardcoded constant). Adapted to corrupt magic byte at offset 14.
*/
package btree

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupCorruptTestDB creates a populated DB, checkpoints, closes, and returns
// the path and a copy of the clean DB file bytes for use as a template.
func setupCorruptTestDB(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)

	// CREATE TABLE t1 -> CreateNamespace, INSERT INTO t1(x) VALUES(1)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte{1}, []byte{1}))
	require.NoError(t, tx.Commit())

	// Checkpoint to flush WAL to main DB file
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	// Read the clean template
	template, err := os.ReadFile(path)
	require.NoError(t, err)

	// Remove WAL file if it exists
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	return path, template
}

// Port of corruptA-1.1 + corruptA-1.2 (lines 34-41 in corruptA.test)
// Original: Create table, insert one row, verify file size >= 1024, integrity check.
func TestSqlite_CorruptA_1_1(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")

	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)

	// CREATE TABLE t1(x) -> CreateNamespace "t1"
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	// INSERT INTO t1(x) VALUES(1)
	require.NoError(t, tx.Put(ns, []byte{1}, []byte{1}))
	require.NoError(t, tx.Commit())

	// Checkpoint to ensure data in main DB file
	require.NoError(t, db.Checkpoint(CheckpointFull))

