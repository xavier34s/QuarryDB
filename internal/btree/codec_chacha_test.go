package btree

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func TestChaCha20Poly1305Codec_Overhead(t *testing.T) {
	key := make([]byte, 32)
	c, err := NewChaCha20Poly1305Codec(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Overhead(); got != 32 {
		t.Fatalf("Overhead = %d, want 32", got)
	}
}

func TestXChaCha20Poly1305Codec_Overhead(t *testing.T) {
	key := make([]byte, 32)
	c, err := NewXChaCha20Poly1305Codec(key)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Overhead(); got != 48 {
		t.Fatalf("Overhead = %d, want 48", got)
	}
}

func testChachaRoundTrip(t *testing.T, c Codec) {
	t.Helper()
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
	pt := make([]byte, pageSize)
	out, err := c.Decrypt(pt, ct, 7, &aeadScratch{})
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	bodyLen := pageSize - c.Overhead()
	if !bytes.Equal(out[:bodyLen], srcCopy[:bodyLen]) {
		t.Fatalf("round-trip body mismatch")
	}
}

func TestChaCha20Poly1305Codec_RoundTrip(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	c, _ := NewChaCha20Poly1305Codec(key)
	testChachaRoundTrip(t, c)
}

func TestXChaCha20Poly1305Codec_RoundTrip(t *testing.T) {
	key := make([]byte, 32)
	rand.Read(key)
	c, _ := NewXChaCha20Poly1305Codec(key)
	testChachaRoundTrip(t, c)
}
