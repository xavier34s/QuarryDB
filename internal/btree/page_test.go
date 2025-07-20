package btree

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDBHeaderSerializeDeserialize(t *testing.T) {
	h := dbHeader{
		PageSize:         4096,
		WriteVersion:     2,
		ReadVersion:      2,
		ReservedSpace:    0,
		FileChangeCount:  42,
		DatabaseSize:     10,
		FirstFreelistPg:  3,
		TotalFreelistPgs: 1,
		SchemaCookie:     5,
		SchemaFormat:     5,
		DefaultCacheSize: 2000,
		TextEncoding:     1,
		UserVersion:      7,
		AppID:            12345,
		VersionValidFor:  42,
	}

	buf := make([]byte, dbHeaderSize)
	h.serialize(buf)

	// New databases carry the v2 magic across the whole 16-byte field.
	// Literal on purpose: a rename or edit of dbMagicV2 must fail here rather
	// than pass by comparing the constant against itself.
	assert.Equal(t, "quarrydb v2\x00\x00\x00\x00", string(buf[0:16]))

	var h2 dbHeader
	require.NoError(t, h2.deserialize(buf))
	assert.Equal(t, h.PageSize, h2.PageSize)
	assert.Equal(t, h.WriteVersion, h2.WriteVersion)
	assert.Equal(t, h.ReadVersion, h2.ReadVersion)
	assert.Equal(t, h.FileChangeCount, h2.FileChangeCount)
	assert.Equal(t, h.DatabaseSize, h2.DatabaseSize)
	assert.Equal(t, h.FirstFreelistPg, h2.FirstFreelistPg)
	assert.Equal(t, h.TotalFreelistPgs, h2.TotalFreelistPgs)
	assert.Equal(t, h.SchemaCookie, h2.SchemaCookie)
	assert.Equal(t, h.SchemaFormat, h2.SchemaFormat)
	assert.Equal(t, h.DefaultCacheSize, h2.DefaultCacheSize)
	assert.Equal(t, h.TextEncoding, h2.TextEncoding)
	assert.Equal(t, h.UserVersion, h2.UserVersion)
	assert.Equal(t, h.AppID, h2.AppID)
	assert.Equal(t, h.VersionValidFor, h2.VersionValidFor)
}

func TestDBHeaderPageSize65536(t *testing.T) {
	h := dbHeader{PageSize: 65536, WriteVersion: 2, ReadVersion: 2}
	buf := make([]byte, dbHeaderSize)
	h.serialize(buf)

	// Page size 65536 should be stored as 1
	assert.Equal(t, uint8(0), buf[16])
	assert.Equal(t, uint8(1), buf[17])

	var h2 dbHeader
	require.NoError(t, h2.deserialize(buf))
	assert.Equal(t, uint32(65536), h2.PageSize)
}

func TestDBHeaderDeserializeCorrupt(t *testing.T) {
	// Too short
	var h dbHeader
	assert.ErrorIs(t, h.deserialize(make([]byte, 50)), ErrCorrupt)

	// Wrong magic
	buf := make([]byte, dbHeaderSize)
	copy(buf[0:16], "Wrong magic str\x00")
	assert.ErrorIs(t, h.deserialize(buf), ErrCorrupt)
}

// TestDeserializeBadPayloadFraction asserts that deserialize rejects a
// page-1 header whose embedded-payload-fraction bytes 21-23 are not exactly
// 64/32/32, mirroring C lockBtree (btree.c:3371-3373,
// memcmp(&page1[21],"\100\040\040",3) -> SQLITE_NOTADB). This guards against a
// non-quarrydb / non-SQLite-shaped file whose magic coincidentally matches but
// whose fraction bytes do not.
func TestDeserializeBadPayloadFraction(t *testing.T) {
	// Build a fully valid, round-trippable header via serialize() so only the
	// fraction bytes are under test.
	base := dbHeader{PageSize: 4096, WriteVersion: 2, ReadVersion: 2, DatabaseSize: 1}
	good := make([]byte, dbHeaderSize)
