package btree

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestAESCodec_Overhead(t *testing.T) {
	key := make([]byte, 32)
	c, err := NewAESCodec(key)
	if err != nil {
		t.Fatalf("NewAESCodec: %v", err)
	}
	if got := c.Overhead(); got != 32 {
		t.Fatalf("Overhead = %d, want 32", got)
	}
}

func TestAESCodec_RoundTrip(t *testing.T) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	c, err := NewAESCodec(key)
	if err != nil {
		t.Fatal(err)
	}

	pageSize := 4096
	src := make([]byte, pageSize)
	if _, err := rand.Read(src[:pageSize-c.Overhead()]); err != nil {
		t.Fatal(err)
	}
	srcCopy := make([]byte, pageSize)
	copy(srcCopy, src)

	dst := make([]byte, pageSize)
	ct, err := c.Encrypt(dst, src, 7, &aeadScratch{})
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if len(ct) != pageSize {
		t.Fatalf("ciphertext length = %d, want %d", len(ct), pageSize)
	}
	// Plaintext must not equal ciphertext (sanity).
	if bytes.Equal(ct[:pageSize-c.Overhead()], srcCopy[:pageSize-c.Overhead()]) {
		t.Fatalf("ciphertext body matches plaintext — encryption didn't run")
	}

	pt := make([]byte, pageSize)
	out, err := c.Decrypt(pt, ct, 7, &aeadScratch{})
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
