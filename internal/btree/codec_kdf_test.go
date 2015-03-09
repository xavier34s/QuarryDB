package btree

import (
	"bytes"
	"testing"
)

func TestDeriveKey_DeterministicForSameInput(t *testing.T) {
	pass := []byte("correct horse battery staple")
	salt := bytes.Repeat([]byte{0xAB}, 16)
	k1 := DeriveKey(pass, salt, 1000)
	k2 := DeriveKey(pass, salt, 1000)
