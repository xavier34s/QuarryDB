package btree

import (
	"sync/atomic"
	"testing"
)

func testAEADOnError(t *testing.T, mk func() (Codec, error)) {
	t.Helper()
	c, err := mk()
	if err != nil {
		t.Fatal(err)
	}
	sink, ok := c.(OnErrorSink)
	if !ok {
		t.Fatalf("codec %T does not implement OnErrorSink", c)
