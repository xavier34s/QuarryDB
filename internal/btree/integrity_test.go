package btree

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// === Basic integrity check tests ===

func TestIntegrityCheckEmpty(t *testing.T) {
	db := tempDB(t)
	require.NoError(t, db.IntegrityCheck())
}

func TestIntegrityCheckBasic(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("key-%04d", i)
		val := fmt.Sprintf("value-%04d", i)
		require.NoError(t, tx.Put(ns, []byte(key), []byte(val)))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.IntegrityCheck())
}

func TestIntegrityCheckAfterDeletes(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	// Insert enough keys to create multiple pages and a freelist
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 200; i++ {
		key := fmt.Sprintf("key-%04d", i)
		val := fmt.Sprintf("value-%04d", i)
		require.NoError(t, tx.Put(ns, []byte(key), []byte(val)))
	}
	require.NoError(t, tx.Commit())

	// Delete half to populate the freelist
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 200; i += 2 {
		key := fmt.Sprintf("key-%04d", i)
		require.NoError(t, tx.Delete(ns, []byte(key)))
	}
	require.NoError(t, tx.Commit())

	require.NoError(t, db.IntegrityCheck())
}

func TestIntegrityCheckMultipleNamespaces(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns1, err := tx.CreateNamespace("alpha")
	require.NoError(t, err)
	ns2, err := tx.CreateNamespace("beta")
	require.NoError(t, err)

	for i := 0; i < 50; i++ {
		key := fmt.Sprintf("k%04d", i)
		require.NoError(t, tx.Put(ns1, []byte(key), []byte("val1")))
		require.NoError(t, tx.Put(ns2, []byte(key), []byte("val2")))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.IntegrityCheck())
}

func TestIntegrityCheckOverflow(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	// Insert enough overflow values to trigger leaf splits.
	// Overflow chains must be preserved through collect/rebuild (no orphan pages).
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 10; i++ {
		key := fmt.Sprintf("big-%04d", i)
		val := make([]byte, 5000) // > maxLocalPayload, forces overflow
		for j := range val {
			val[j] = byte(i)
		}
		require.NoError(t, tx.Put(ns, []byte(key), val))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.IntegrityCheck())
}

func TestIntegrityCheckAfterCheckpoint(t *testing.T) {
	db, ns := tempDBWithNS(t, "test")

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("key-%04d", i)
		require.NoError(t, tx.Put(ns, []byte(key), []byte("val")))
	}
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.IntegrityCheck())
}

// === Corruption detection tests ===

func TestIntegrityCheckCorruptPageType(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	defer db.Close()

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("test")
	require.NoError(t, err)
	for i := 0; i < 20; i++ {
		require.NoError(t, tx.Put(ns, []byte(fmt.Sprintf("k%04d", i)), []byte("val")))
	}
	require.NoError(t, tx.Commit())

	rootPage := ns.rootPage

	// Corrupt the page type byte
	tx2, err := db.BeginWrite()
