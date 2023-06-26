package btree

import (
	"bytes"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/zeebo/xxh3"
)

func TestCksumCodec_Overhead(t *testing.T) {
	c := newCksumCodec()
	if got := c.Overhead(); got != 16 {
		t.Fatalf("Overhead() = %d, want 16", got)
	}
}

func TestCksumCodec_RoundTrip(t *testing.T) {
	c := newCksumCodec()
	pageSize := 4096
	src := make([]byte, pageSize)
	for i := range src {
		src[i] = byte(i)
	}
	dst := make([]byte, pageSize)
	var s aeadScratch
	out, err := c.Encrypt(dst, src, 2, &s)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if len(out) != pageSize {
		t.Fatalf("Encrypt len = %d, want %d", len(out), pageSize)
	}
	h := xxh3.Hash128(out[:pageSize-16])
	var want [16]byte
	putUint128LE(want[:], h)
	if !bytes.Equal(out[pageSize-16:], want[:]) {
		t.Fatalf("trailer = %x, want %x", out[pageSize-16:], want)
	}
	dst2 := make([]byte, pageSize)
	plain, err := c.Decrypt(dst2, out, 2, &s)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if !bytes.Equal(plain[:pageSize-16], src[:pageSize-16]) {
		t.Fatal("Decrypt body mismatch")
