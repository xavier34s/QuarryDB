package quarrydb

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

func TestIndexFormat_TableMatchesVersion(t *testing.T) {
	assert.Equal(t, indexFormatVersion, len(indexFormatChanges))
}

func TestIndexFormat_Outdated(t *testing.T) {
	plain := IndexInfo{Fields: []string{"a", "-b"}}
	sparse := IndexInfo{Fields: []string{"a"}, Sparse: true}
	dotted := IndexInfo{Fields: []string{"a", "b.c"}}
	shared := IndexInfo{Fields: []string{"items.sku", "items.qty"}}
	for _, tc := range []struct {
		name   string
		stored int
		info   IndexInfo
		want   bool
	}{
		{"unversioned plain", 0, plain, false},
		{"unversioned sparse", 0, sparse, true},
		{"unversioned dotted", 0, dotted, true},
		{"unversioned shared array", 0, shared, true},
		{"current sparse", indexFormatVersion, sparse, false},
		{"current dotted", indexFormatVersion, dotted, false},
		{"newer build", indexFormatVersion + 1, sparse, true},
		{"newer build plain", indexFormatVersion + 1, plain, true},
	} {
		assert.Equal(t, tc.want, indexFormatOutdated(tc.stored, tc.info), tc.name)
	}
}

// A ddlTx commits catalog edits as schema-changing DDL of some build.
type ddlTx func(t *testing.T, d *db, do func(tx *btree.WriteTx) error)

// thisBuildTx commits through this build's commit path: the index format
// stamp follows the schema cookie, so the next Open trusts it.
func thisBuildTx(t *testing.T, d *db, do func(tx *btree.WriteTx) error) {
	t.Helper()
	require.NoError(t, d.doWriteTx(ctx, func(tx *btree.WriteTx) error {
		tx.MarkSchemaChanged()
		return do(tx)
	}))
}

// otherBuildTx commits as a build that does not maintain the index format
// stamp: a raw btree transaction bumps the schema cookie without the commit
// hook, leaving the stamp behind, so the next Open walks the catalog.
func otherBuildTx(t *testing.T, d *db, do func(tx *btree.WriteTx) error) {
	t.Helper()
	tx, err := d.btreeDB.BeginWrite()
	require.NoError(t, err)
	tx.MarkSchemaChanged()
	if err = do(tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	require.NoError(t, tx.Commit())
}

// readSettled returns the format settled record.
func readSettled(t *testing.T, d *db) (format int, cookie uint32, ok bool) {
	t.Helper()
	require.NoError(t, d.doReadTx(ctx, func(tx *btree.ReadTx) (err error) {
		format, cookie, ok, err = d.readFormatSettled(tx)
		return err
	}))
	return format, cookie, ok
}

// assertSettled checks that the settled record holds the current format at
// the database's current schema cookie, so the next Open skips the walk.
func assertSettled(t *testing.T, fx *fixture) {
	t.Helper()
	format, cookie, ok := readSettled(t, fx.DB.(*db))
	require.True(t, ok, "no settled record")
	assert.Equal(t, indexFormatVersion, format)
	assert.Equal(t, schemaCookie(t, fx), cookie)
}

// legacyIndex makes an index look built by a pre-versioning release, as DDL
// of a build without the stamp (otherBuildTx): the catalog record loses its
// stamp, the entries are cleared (so a rebuild is observable through Len),
// and the multikey marker is set (a rebuild resets it from the data).
func legacyIndex(t *testing.T, c *collection, name string) {
	t.Helper()
	legacyIndexBy(t, c, name, otherBuildTx)
}

// legacyIndexBy is legacyIndex committing through the given build.
func legacyIndexBy(t *testing.T, c *collection, name string, commit ddlTx) {
	t.Helper()
	var idx *index
	for _, i := range c.loadIndexes() {
		if i.info.Name == name {
			idx = i
		}
	}
	require.NotNil(t, idx)
	commit(t, c.db, func(tx *btree.WriteTx) error {
		key := indexKey(c.cur().name, name)
		raw, err := tx.AppendValue(c.db.systemNS, key, nil)
		if err != nil {
			return err
		}
		var p anyenc.Parser
		v, err := p.Parse(raw)
		if err != nil {
			return err
		}
		v.Del("v")
		if err = tx.Put(c.db.systemNS, key, v.MarshalTo(nil)); err != nil {
			return err
		}
		if err = tx.Put(c.db.systemNS, multikeyKey(idx.ns.Name()), mkValMultiKey); err != nil {
			return err
		}
		cursor := tx.NewCursor(idx.ns)
		defer cursor.Close()
		var keys [][]byte
		for err = cursor.First(); err == nil && cursor.Valid(); err = cursor.Next() {
			k, kErr := cursor.Key()
			if kErr != nil {
				return kErr
			}
			keys = append(keys, append([]byte(nil), k...))
		}
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err = tx.Delete(idx.ns, k); err != nil {
				return err
			}
		}
		return nil
	})
}

func readIndexFormat(t *testing.T, c *collection, name string) int {
	t.Helper()
	var format int
	require.NoError(t, c.db.doReadTx(ctx, func(tx *btree.ReadTx) (err error) {
		format, err = c.db.readIndexFormat(tx, c.cur().name, name)
		return err
	}))
	return format
}

func readMultikey(t *testing.T, c *collection, name string) []byte {
	t.Helper()
	var mk []byte
	require.NoError(t, c.db.doReadTx(ctx, func(tx *btree.ReadTx) (err error) {
		mk, err = tx.AppendValue(c.db.systemNS, multikeyKey(indexNsName(c.cur().name, name)), nil)
		return err
	}))
	return mk
}

const legacyDocs = 20

// legacyFixture builds a collection with a sparse, a dotted-path and a plain
// index, all made to look pre-versioning, and closes the db. The caller
// reopens it, which rebuilds the sparse and dotted-path ones.
func legacyFixture(t *testing.T) (dir string) {
	dir = t.TempDir()
	fx := newFixturePath(t, dir)
	coll, err := fx.CreateCollection(ctx, "test")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx,
		IndexInfo{Name: "sparse", Fields: []string{"a"}, Sparse: true},
		IndexInfo{Name: "dotted", Fields: []string{"b.c"}},
		IndexInfo{Name: "plain", Fields: []string{"a"}},
	))
	for i := 0; i < legacyDocs; i++ {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(
			fmt.Sprintf(`{"id":%d,"a":%d,"b":{"c":%d}}`, i, i, i))))
	}
	c := coll.(*collection)
	for _, name := range []string{"sparse", "dotted", "plain"} {
		legacyIndex(t, c, name)
		assert.Equal(t, 0, readIndexFormat(t, c, name))
	}
	require.NoError(t, fx.Close())
	return dir
}

