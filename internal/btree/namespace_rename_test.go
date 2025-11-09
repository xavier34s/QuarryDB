package btree

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenameNamespace(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	ns, err := tx.CreateNamespace("old")
	require.NoError(t, err)
	require.NoError(t, tx.Put(ns, []byte("k1"), []byte("v1")))
	require.NoError(t, tx.Put(ns, []byte("k2"), []byte("v2")))
	require.NoError(t, tx.Commit())
	oldRoot := ns.RootPage()

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.RenameNamespace("old", "new"))
	require.NoError(t, tx2.Commit())

	renamed, err := db.GetNamespace("new")
	require.NoError(t, err)
	assert.Equal(t, oldRoot, renamed.RootPage(), "root page must be reused")

	_, err = db.GetNamespace("old")
	assert.ErrorIs(t, err, ErrNamespaceNotFound)

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	v1, err := rtx.Get(renamed, []byte("k1"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v1"), v1)
	v2, err := rtx.Get(renamed, []byte("k2"))
	require.NoError(t, err)
	assert.Equal(t, []byte("v2"), v2)
	require.NoError(t, rtx.Rollback())

	names, err := db.ListNamespaces()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"new"}, names)

	require.NoError(t, db.IntegrityCheck())
}

func TestRenameNamespaceNotFound(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	assert.ErrorIs(t, tx.RenameNamespace("missing", "whatever"), ErrNamespaceNotFound)
	// The tx stays usable after a failed rename of a missing namespace.
	_, err = tx.CreateNamespace("still-works")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

func TestRenameNamespaceExists(t *testing.T) {
	db := tempDB(t)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	src, err := tx.CreateNamespace("src")
	require.NoError(t, err)
	dst, err := tx.CreateNamespace("dst")
	require.NoError(t, err)
	require.NoError(t, tx.Put(dst, []byte("k"), []byte("dst-data")))
	require.NoError(t, tx.Commit())
	_ = src

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	assert.ErrorIs(t, tx2.RenameNamespace("src", "dst"), ErrNamespaceExists)
	require.NoError(t, tx2.Rollback())

	// Target namespace data untouched.
	dstNs, err := db.GetNamespace("dst")
	require.NoError(t, err)
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	v, err := rtx.Get(dstNs, []byte("k"))
	require.NoError(t, err)
	assert.Equal(t, []byte("dst-data"), v)
	require.NoError(t, rtx.Rollback())
}

func TestRenameNamespaceClosedTx(t *testing.T) {
	db, _ := tempDBWithNS(t, "a")
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	assert.ErrorIs(t, tx.RenameNamespace("a", "b"), ErrTxClosed)

	tx2, err := db.BeginWrite()
	require.NoError(t, err)
	require.NoError(t, tx2.Rollback())
	assert.ErrorIs(t, tx2.RenameNamespace("a", "b"), ErrTxClosed)
}

func TestRenameNamespaceSameName(t *testing.T) {
	db, _ := tempDBWithNS(t, "same")
