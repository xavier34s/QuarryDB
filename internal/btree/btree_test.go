package btree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tempDB(t *testing.T) *DB {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func tempDBWithNS(t *testing.T, nsName string) (*DB, *Namespace) {
	t.Helper()
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace(nsName)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return db, ns
}

// === Open/Close Tests ===

func TestOpenClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	require.NoError(t, db.Close())
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestOpenInvalidPageSize(t *testing.T) {
	dir := t.TempDir()
	_, err := testOpen(t, filepath.Join(dir, "t.db"), Options{PageSize: 100})
	assert.Error(t, err)
	_, err = testOpen(t, filepath.Join(dir, "t.db"), Options{PageSize: 3000})
	assert.Error(t, err)
}

func TestOpenDefaultOptions(t *testing.T) {
	opts := DefaultOptions()
	assert.Equal(t, uint32(DefaultPageSize), opts.PageSize)
	assert.Equal(t, defaultCacheSize, opts.CacheSize)
}

func TestCloseDouble(t *testing.T) {
	db := tempDB(t)
	require.NoError(t, db.Close())
	assert.ErrorIs(t, db.Close(), ErrClosed)
}

func TestDBPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	assert.Equal(t, path, db.Path())
	db.Close()

	// In-memory databases report an empty path, matching SQLite's
	// sqlite3BtreeGetFilename -> sqlite3PagerFilename(pPager, nullIfMemDb=1).
	memDB, err := testOpen(t, "ignored.db", Options{InMemory: true})
	require.NoError(t, err)
	assert.Equal(t, "", memDB.Path())
	memDB.Close()
}

// === Reopen / Persistence Tests ===

func TestReopenDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("items")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("key1"), []byte("val1")))
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	db2, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	defer db2.Close()
	rtx, err := db2.BeginRead()
	require.NoError(t, err)
	ns2, err := db2.getNamespaceLocked("items")
	require.NoError(t, err)
	val, err := rtx.Get(ns2, []byte("key1"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val1"), val)
	require.NoError(t, rtx.Rollback())
}

func TestReopenMultipleNamespaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	db, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns1, err := tx.CreateNamespace("a")
	require.NoError(t, err)
	ns2, err := tx.CreateNamespace("b")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns1, []byte("k1"), []byte("v1")))
	require.NoError(t, tx.Put(ns2, []byte("k2"), []byte("v2")))
	require.NoError(t, tx.Commit())
	require.NoError(t, db.Checkpoint(CheckpointFull))
	require.NoError(t, db.Close())

	db2, err := testOpen(t, path, DefaultOptions())
	require.NoError(t, err)
	defer db2.Close()
	names, err := db2.ListNamespaces()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"a", "b"}, names)
}

// === Namespace Tests ===

func TestNamespaces(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns1, err := tx.CreateNamespace("ns1")
	require.NoError(t, err)
	ns2, err := tx.CreateNamespace("ns2")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns1, []byte("a"), []byte("1")))
	require.NoError(t, tx.Put(ns2, []byte("b"), []byte("2")))
	require.NoError(t, tx.Commit())
	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ns1", "ns2"}, names)
}

func TestCreateManyNamespaces(t *testing.T) {
	db := tempDB(t)
	// Creating >233 namespaces triggers a page 1 split in the master table btree.
	// This verifies namespace operations work when page 1 is an interior node.
	const count = 300
	for i := range count {
		name := fmt.Sprintf("ns-%04d", i)
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		_, err = tx.CreateNamespace(name)
		require.NoError(t, err, "namespace %d (%s)", i, name)
		require.NoError(t, tx.Commit())
	}
	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Len(t, names, count)

	// Verify all namespaces are retrievable
	for i := range count {
		name := fmt.Sprintf("ns-%04d", i)
		ns, err := db.GetNamespace(name)
		require.NoError(t, err, "GetNamespace %s", name)
		assert.Equal(t, name, ns.Name())
	}
}

func TestNamespaceDuplicate(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("dup")
	require.NoError(t, err)
	_, err = tx.CreateNamespace("dup")
	assert.ErrorIs(t, err, ErrNamespaceExists)
	require.NoError(t, tx.Commit())
}

func TestNamespaceNotFound(t *testing.T) {
	db := tempDB(t)
	_, err := db.GetNamespace("nonexistent")
	assert.ErrorIs(t, err, ErrNamespaceNotFound)
}

func TestNamespaceGetAfterCreate(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("test")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	ns, err := db.GetNamespace("test")
	require.NoError(t, err)
	assert.Equal(t, "test", ns.Name())
	assert.NotEqual(t, uint32(0), ns.RootPage())
}

func TestDeleteNamespace(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("temp")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.DeleteNamespace("temp"))
	require.NoError(t, tx2.Commit())

	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestDeleteNamespaceNotFound(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	assert.ErrorIs(t, tx.DeleteNamespace("missing"), ErrNamespaceNotFound)
	require.NoError(t, tx.Rollback())
}

func TestListNamespacesEmpty(t *testing.T) {
	db := tempDB(t)
	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.Empty(t, names)
}

func TestNamespaceIsolation(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns1, err := tx.CreateNamespace("a")
	require.NoError(t, err)
	ns2, err := tx.CreateNamespace("b")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns1, []byte("key"), []byte("val-a")))
	require.NoError(t, tx.Put(ns2, []byte("key"), []byte("val-b")))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns1r, _ := db.getNamespaceLocked("a")
	ns2r, _ := db.getNamespaceLocked("b")
	v1, err := rtx.Get(ns1r, []byte("key"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val-a"), v1)
	v2, err := rtx.Get(ns2r, []byte("key"))
	require.NoError(t, err)
	assert.Equal(t, []byte("val-b"), v2)
	require.NoError(t, rtx.Rollback())
}

// === Put/Get/Delete Tests ===

func TestPutGetDelete(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("hello"), []byte("world")))
	val, err := tx.Get(ns, []byte("hello"))
	require.NoError(t, err)
	assert.Equal(t, []byte("world"), val)
	require.NoError(t, tx.Delete(ns, []byte("hello")))
	_, err = tx.Get(ns, []byte("hello"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
	require.NoError(t, tx.Commit())
}

func TestUpdate(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v1")))
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v2")))
	val, err := tx.Get(ns, []byte("k"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v2"), val)
	require.NoError(t, tx.Commit())
}

func TestDeleteNonExistent(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	err = tx.Delete(ns, []byte("nonexistent"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
	require.NoError(t, tx.Rollback())
}

func TestGetNonExistent(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	_, err = rtx.Get(ns, []byte("nope"))
	assert.ErrorIs(t, err, ErrKeyNotFound)
	require.NoError(t, rtx.Rollback())
}

func TestHas(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("exists"), []byte("yes")))

	has, err := tx.Has(ns, []byte("exists"))
	require.NoError(t, err)
	assert.True(t, has)

	has, err = tx.Has(ns, []byte("missing"))
	require.NoError(t, err)
	assert.False(t, has)
	require.NoError(t, tx.Commit())
}

// TestReadTx_Has_NoValueAlloc pins the alloc-free guarantee of the
// rewritten Has — a hot-cache existence probe must not allocate. If a
// future change reintroduces a per-call alloc (e.g. wrapping Has in a
// checksum-scratch layer that allocs a buffer), this test fails.
func TestReadTx_Has_NoValueAlloc(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := range 100 {
		k := fmt.Appendf(nil, "key-%05d", i)
		v := fmt.Appendf(nil, "val-%05d", i)
		require.NoError(t, tx.Put(ns, k, v))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns2, _ := db.getNamespaceLocked("data")

	probe := []byte("key-00050")
	// Warm: load pages into pcache.
	for range 10 {
		_, err := rtx.Has(ns2, probe)
		require.NoError(t, err)
	}

	allocs := testing.AllocsPerRun(100, func() {
		_, _ = rtx.Has(ns2, probe)
	})
	assert.Zero(t, allocs, "tx.Has must not allocate on hot cache")
}

// TestReadTx_NewCursor_SeekAllocsCursorOnly pins that a reader's cursor
// descent allocates nothing beyond the Cursor: the page stack is the
// cursor's inline buffer, on a tree deep enough to need several frames.
func TestReadTx_NewCursor_SeekAllocsCursorOnly(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	val := bytes.Repeat([]byte("v"), 200)
	for i := range 5000 {
		require.NoError(t, tx.Put(ns, fmt.Appendf(nil, "key-%05d", i), val))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns2, _ := db.getNamespaceLocked("data")

	probe := []byte("key-02500")
	seek := func() {
		c := rtx.NewCursor(ns2)
		_ = c.Seek(probe)
		c.Close()
	}
	// Warm: load the path's pages into pcache, and check the tree has depth.
	seek()
	c := rtx.NewCursor(ns2)
	require.NoError(t, c.Seek(probe))
	require.Greater(t, len(c.stack), 1, "test needs a multi-level tree")
	c.Close()

	allocs := testing.AllocsPerRun(100, seek)
	assert.Equal(t, 1.0, allocs, "a seek must allocate only the Cursor")
}

// TestReadTx_Has_NotFound pins (false, nil) for missing keys via ReadTx.
func TestReadTx_Has_NotFound(t *testing.T) {
	db, ns := tempDBWithNS(t, "data")
	wtx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, wtx.Put(ns, []byte("a"), []byte("1")))
	require.NoError(t, wtx.Put(ns, []byte("c"), []byte("3")))
	require.NoError(t, wtx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns2, _ := db.getNamespaceLocked("data")

	has, err := rtx.Has(ns2, []byte("b"))
	require.NoError(t, err)
	assert.False(t, has)

	has, err = rtx.Has(ns2, []byte("a"))
	require.NoError(t, err)
	assert.True(t, has)
}

// TestReadTx_Has_OverflowKey exercises the overflow-key compare path in
// searchLeafWithOverflow — the same descent helper AppendValue uses for
// overflow keys, now exercised through Has.
func TestReadTx_Has_OverflowKey(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("t1")
	require.NoError(t, err)

	bigKey := bytes.Repeat([]byte("k"), 200)
	require.NoError(t, tx.Put(ns, bigKey, make([]byte, 400)))
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	has, err := rtx.Has(ns, bigKey)
	require.NoError(t, err)
	assert.True(t, has, "overflow key must be findable via Has")

	// Different long key that doesn't exist.
	otherBig := bytes.Repeat([]byte("z"), 200)
	has, err = rtx.Has(ns, otherBig)
	require.NoError(t, err)
	assert.False(t, has)
}

// TestReadTx_Has_MultiLevelDescent exercises Has on a tree tall enough to
// require interior-page descent (not just a single leaf). Pins that the
// interior loop and page-release pairing are correct.
func TestReadTx_Has_MultiLevelDescent(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	// Enough keys to force at least one split. With 512-byte pages and
	// ~30-byte values, ~50+ keys forces an interior page.
	const n = 200
	for i := range n {
		k := fmt.Appendf(nil, "key-%05d", i)
		v := bytes.Repeat([]byte{byte(i % 253)}, 30)
		require.NoError(t, tx.Put(ns, k, v))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()
	ns2, _ := db.getNamespaceLocked("data")

	for i := range n {
		k := fmt.Appendf(nil, "key-%05d", i)
		has, err := rtx.Has(ns2, k)
		require.NoError(t, err)
		assert.True(t, has, "key-%05d must exist", i)
	}
	has, err := rtx.Has(ns2, []byte("key-99999"))
	require.NoError(t, err)
	assert.False(t, has)
}

func TestMultipleKeys(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := range 100 {
		k := fmt.Appendf(nil, "key-%03d", i)
		v := fmt.Appendf(nil, "val-%03d", i)
		require.NoError(t, tx.Put(ns, k, v))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	for i := range 100 {
		k := fmt.Appendf(nil, "key-%03d", i)
		v := fmt.Appendf(nil, "val-%03d", i)
		got, err := rtx.Get(ns2, k)
		require.NoError(t, err)
		assert.Equal(t, v, got)
	}
	require.NoError(t, rtx.Rollback())
}

func TestLargeDataset(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("big")
	require.NoError(t, err)
	n := 500
	for i := range n {
		k := fmt.Appendf(nil, "key-%05d", i)
		v := fmt.Appendf(nil, "value-%05d-padding-to-make-it-bigger", i)
		require.NoError(t, tx.Put(ns, k, v))
	}
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("big")
	for i := range n {
		k := fmt.Appendf(nil, "key-%05d", i)
		v := fmt.Appendf(nil, "value-%05d-padding-to-make-it-bigger", i)
		got, err := rtx.Get(ns2, k)
		require.NoError(t, err, "failed to get key-%05d", i)
		assert.Equal(t, v, got)
	}
	require.NoError(t, rtx.Rollback())
}

func TestUpdateMultiple(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%03d", i)
		require.NoError(t, tx.Put(ns, k, []byte("original")))
	}
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%03d", i)
		require.NoError(t, tx.Put(ns, k, []byte("updated")))
	}
	for i := range 50 {
		k := fmt.Appendf(nil, "key-%03d", i)
		v, err := tx.Get(ns, k)
		require.NoError(t, err)
		assert.Equal(t, []byte("updated"), v)
	}
	require.NoError(t, tx.Commit())
}

func TestDeleteAllKeys(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	for i := range 20 {
		k := fmt.Appendf(nil, "key-%03d", i)
		require.NoError(t, tx.Put(ns, k, []byte("val")))
	}
	for i := range 20 {
		k := fmt.Appendf(nil, "key-%03d", i)
		require.NoError(t, tx.Delete(ns, k))
	}
	for i := range 20 {
		k := fmt.Appendf(nil, "key-%03d", i)
		has, err := tx.Has(ns, k)
		require.NoError(t, err)
		assert.False(t, has)
	}
	require.NoError(t, tx.Commit())
}

// === Transaction Tests ===

func TestRollback(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("data")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k"), []byte("v")))
	require.NoError(t, tx.Commit())

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	ns2, _ := db.getNamespaceLocked("data")
	require.NoError(t, tx2.Put(ns2, []byte("k"), []byte("changed")))
	require.NoError(t, tx2.Rollback())

