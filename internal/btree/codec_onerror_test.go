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
	}
	var fired uint32
	var gotPgno uint32
	sink.SetOnError(func(pgno uint32, _ error) {
		atomic.StoreUint32(&fired, 1)
		atomic.StoreUint32(&gotPgno, pgno)
	})
	pageSize := 4096
	src := make([]byte, pageSize)
	for i := range src {
		src[i] = byte(i)
	}
	dst := make([]byte, pageSize)
	var s aeadScratch
