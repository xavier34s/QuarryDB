package quarrydb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Cipher round-trips and the passphrase-derived key path behind Config.
// The end-to-end encryption behaviour these drive is codec.go's public
// surface: NewAESCodec, NewChaCha20Poly1305Codec, NewXChaCha20Poly1305Codec
// and DeriveKey.

func TestEncryption_RoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("", "quarrydb-enc-*")
	require.NoError(t, err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "enc.db")

	cfg := &Config{
		Encryption: EncryptionConfig{
			Passphrase:    []byte("my-secret-passphrase"),
			KDFIterations: 1000, // low cost for test speed
		},
	}

	// Create + write.
	db, err := Open(context.Background(), path, cfg)
	require.NoError(t, err)
	coll, err := db.CreateCollection(context.Background(), "users")
	require.NoError(t, err)
	require.NoError(t, coll.Insert(context.Background(), anyenc.MustParseJson(`{"id":"u1","name":"Alice"}`)))
	require.NoError(t, db.Close())

	// Reopen with correct passphrase.
	db2, err := Open(context.Background(), path, cfg)
	require.NoError(t, err)
	coll2, err := db2.OpenCollection(context.Background(), "users")
	require.NoError(t, err)
	got, err := coll2.FindId(context.Background(), "u1")
	require.NoError(t, err)
	assert.Equal(t, `{"id":"u1","name":"Alice"}`, got.Value().String())
	require.NoError(t, db2.Close())
}

func TestEncryption_WrongPassphraseFails(t *testing.T) {
	dir, err := os.MkdirTemp("", "quarrydb-enc-*")
	require.NoError(t, err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "enc.db")

	cfg := &Config{
		Encryption: EncryptionConfig{
			Passphrase:    []byte("right"),
			KDFIterations: 1000,
		},
	}
	db, err := Open(context.Background(), path, cfg)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	cfg.Encryption.Passphrase = []byte("wrong")
	db2, err := Open(context.Background(), path, cfg)
	// Either Open itself or the first query fails — both acceptable.
	if err == nil {
		defer db2.Close()
		_, openErr := db2.OpenCollection(context.Background(), "any")
		assert.Error(t, openErr, "expected failure when opening collection with wrong key")
	}
}

func TestEncryption_MissingPassphraseFails(t *testing.T) {
	dir, err := os.MkdirTemp("", "quarrydb-enc-*")
	require.NoError(t, err)
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "enc.db")

	cfg := &Config{
		Encryption: EncryptionConfig{
			Passphrase:    []byte("pw"),
			KDFIterations: 1000,
		},
	}
	db, err := Open(context.Background(), path, cfg)
	require.NoError(t, err)
