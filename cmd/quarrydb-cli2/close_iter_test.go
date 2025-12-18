package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/stretchr/testify/require"
)

// Test_CloseWithOpenIter reproduces the "Ctrl+C freezes forever" bug.
//
// A find() that returns more than one page (batchSize=30) stores the still-open
// iterator in conn.lastIter and prints `Type "it" for more`. That iterator
// holds a read transaction, which holds the btree reader lock. db.Close() blocks
// in db.mu.Lock() ("wait for all active readers to finish") until every reader
// drains, so a leaked iterator hangs Close — and thus the whole process — on
// exit. lineClose() must close the iterator before closing the db.
func Test_CloseWithOpenIter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	require.NoError(t, openConn(path))

	coll, err := conn.db.CreateCollection(mainCtx.Ctx(), "coll")
	require.NoError(t, err)

	// Insert more than one page so the iterator is left open.
	docs := make([]*anyenc.Value, 35)
	for i := range docs {
		docs[i] = anyenc.MustParseJson(`{"id":"` + string(rune('a'+i%26)) + intToStr(i) + `"}`)
	}
	require.NoError(t, coll.Insert(mainCtx.Ctx(), docs...))

	cmd := Cmd{Cmd: "find", Collection: "coll", Query: Query{Find: json.RawMessage("{}")}}
	_, err = conn.Find(cmd)
	require.NoError(t, err)

	// Precondition: the paged result left an iterator (and its read tx) open.
	require.NotNil(t, conn.lastIter, "find of >30 docs must leave a paged iterator open")

	// Mimic lineClose()'s teardown order. The fix is that closeLastIter() runs
	// before db.Close(); without it, db.Close() never returns.
	done := make(chan error, 1)
	go func() {
		conn.closeLastIter()
