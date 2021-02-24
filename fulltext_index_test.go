package quarrydb

import (
	"encoding/binary"
	"fmt"
	"os"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/internal/fts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ftsTestColl creates a collection with a full-text index over the given fields.
func ftsTestColl(t *testing.T, fields ...string) (*fixture, *collection) {
	fx := newFixture(t)
	coll, err := fx.CreateCollection(ctx, "docs")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{
		Kind:   IndexKindFulltext,
		Fields: fields,
	}))
	return fx, coll.(*collection)
}

func insertJSON(t *testing.T, coll Collection, jsons ...string) {
	for _, j := range jsons {
		require.NoError(t, coll.Insert(ctx, anyenc.MustParseJson(j)))
	}
}

// readMeta reads a meta counter from the fts index.
func ftsReadMeta(t *testing.T, c *collection, key []byte) uint64 {
	fxs := c.loadFtsIndexes()
	require.Len(t, fxs, 1)
	fx := fxs[0]
	var n uint64
	require.NoError(t, c.db.doReadTx(ctx, func(tx *btree.ReadTx) error {
		v, err := tx.Get(fx.nsMeta, key)
		if err != nil {
			if err == btree.ErrKeyNotFound {
				return nil
			}
			return err
		}
		n, _ = binary.Uvarint(v)
		return nil
	}))
	return n
}

// ftsVocabDF reads the document frequency of a term, 0 if absent.
func ftsVocabDF(t *testing.T, c *collection, term string) uint64 {
	fx := c.loadFtsIndexes()[0]
	var df uint64
	require.NoError(t, c.db.doReadTx(ctx, func(tx *btree.ReadTx) error {
		v, err := tx.Get(fx.nsVocab, []byte(term))
		if err != nil {
			if err == btree.ErrKeyNotFound {
				return nil
			}
			return err
		}
		df, _ = binary.Uvarint(v)
		return nil
	}))
	return df
}

// ftsTermDocIDs returns the sorted DocIDs in a term's chunk(s). Single chunk
// assumed (small tests).
func ftsTermDocIDs(t *testing.T, c *collection, term string) []uint64 {
	fx := c.loadFtsIndexes()[0]
	var ids []uint64
	require.NoError(t, c.db.doReadTx(ctx, func(tx *btree.ReadTx) error {
		cur := tx.NewCursor(fx.nsPost)
		defer cur.Close()
		prefix := postingsKey(nil, term, 0)
		prefix = prefix[:len(prefix)-8] // strip the chunkID suffix → term prefix
		if err := cur.Seek(prefix); err != nil {
			return err
		}
		for cur.Valid() {
			k, err := cur.Key()
			if err != nil {
				return err
			}
			if len(k) < len(prefix) || string(k[:len(prefix)]) != string(prefix) {
				break
			}
			v, err := cur.Value()
			if err != nil {
				return err
			}
			ps, err := fts.DecodeChunk(nil, v)
			if err != nil {
				return err
			}
			for _, p := range ps {
				ids = append(ids, p.DocID)
			}
			if err := cur.Next(); err != nil {
				return err
			}
		}
		return nil
	}))
	return ids
}

func TestFts_InsertPopulatesIndex(t *testing.T) {
	fx, coll := ftsTestColl(t, "title", "body")
	defer fx.finish()

	insertJSON(t, coll,
		`{"id":"a","title":"Hello World","body":"the quick brown fox"}`,
		`{"id":"b","title":"Hello again","body":"lazy dog sleeps"}`,
	)

	// N = 2 documents indexed
	assert.Equal(t, uint64(2), ftsReadMeta(t, coll, ftsMetaCount))
	// seq advanced to 2
	assert.Equal(t, uint64(2), ftsReadMeta(t, coll, ftsMetaSeq))

	// "hello" appears in both docs → df 2
	assert.Equal(t, uint64(2), ftsVocabDF(t, coll, "hello"))
	// "fox" only in doc a → df 1
	assert.Equal(t, uint64(1), ftsVocabDF(t, coll, "fox"))
	// stop words are indexed (not removed)
	assert.Equal(t, uint64(1), ftsVocabDF(t, coll, "the"))

	// "hello" postings reference both IntDocIDs (1 and 2)
	assert.Equal(t, []uint64{1, 2}, ftsTermDocIDs(t, coll, "hello"))
	assert.Equal(t, []uint64{1}, ftsTermDocIDs(t, coll, "fox"))
}

func TestFts_GetIndexesIncludesFulltext(t *testing.T) {
	fx, coll := ftsTestColl(t, "title", "body")
	defer fx.finish()
	require.NoError(t, coll.EnsureIndex(ctx, IndexInfo{Fields: []string{"year"}}))

	insertJSON(t, coll,
		`{"id":"a","title":"Hello World","body":"the quick brown fox","year":2001}`,
		`{"id":"b","year":2002}`, // no indexable text — excluded from the fts corpus
	)

	indexes := coll.GetIndexes()
	require.Len(t, indexes, 2)
	// Range indexes first, then full-text.
	assert.Equal(t, IndexKindRange, indexes[0].Info().Kind)
	rangeLen, err := indexes[0].Len(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, rangeLen)

	info := indexes[1].Info()
	assert.Equal(t, IndexKindFulltext, info.Kind)
	assert.Equal(t, []string{"title", "body"}, info.Fields)
	ftsLen, err := indexes[1].Len(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, ftsLen)
}

func TestFts_DeleteRemovesPostings(t *testing.T) {
	fx, coll := ftsTestColl(t, "body")
	defer fx.finish()

	insertJSON(t, coll,
		`{"id":"a","body":"shared token alpha"}`,
		`{"id":"b","body":"shared token beta"}`,
	)
	require.NoError(t, coll.DeleteId(ctx, "a"))

	assert.Equal(t, uint64(1), ftsReadMeta(t, coll, ftsMetaCount))
	// "alpha" was only in a → vocab key gone
	assert.Equal(t, uint64(0), ftsVocabDF(t, coll, "alpha"))
	// "shared" still in b → df 1, postings has only b's id (2)
