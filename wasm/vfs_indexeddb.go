//go:build js && wasm

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall/js"
	"time"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
)

// ---------------------------------------------------------------------------
// IDBFS – filesystem backed by IndexedDB
// ---------------------------------------------------------------------------

// IDBFS implements a filesystem using the browser IndexedDB API. Files are loaded
// into memory on OpenFile; reads and writes operate on the in-memory buffer.
// Sync and Close flush dirty data back to IndexedDB.
type IDBFS struct {
	mu sync.RWMutex
	db js.Value // IDBDatabase reference
}

// InitIDBFS opens (or creates) the "quarrydb-vfs" IndexedDB database and
// returns a ready-to-use *IDBFS.
func InitIDBFS() (*IDBFS, error) {
	indexedDB := js.Global().Get("indexedDB")
	if indexedDB.IsUndefined() || indexedDB.IsNull() {
		self := js.Global().Get("self")
		if !self.IsUndefined() && !self.IsNull() {
			indexedDB = self.Get("indexedDB")
		}
	}
	if indexedDB.IsUndefined() || indexedDB.IsNull() {
		return nil, fmt.Errorf("indexeddb: API not available")
	}

	request := indexedDB.Call("open", "quarrydb-vfs", 2)

	ch := make(chan struct{})
	var database js.Value
	var openErr error

	onUpgrade := js.FuncOf(func(_ js.Value, args []js.Value) any {
		db := args[0].Get("target").Get("result")
		names := db.Get("objectStoreNames")
		if names.IsUndefined() || names.IsNull() || !names.Call("contains", "files").Bool() {
			opts := js.Global().Get("Object").New()
			opts.Set("keyPath", "path")
			db.Call("createObjectStore", "files", opts)
		}
		return nil
	})
	onSuccess := js.FuncOf(func(_ js.Value, args []js.Value) any {
		database = args[0].Get("target").Get("result")
		close(ch)
		return nil
	})
	onError := js.FuncOf(func(_ js.Value, _ []js.Value) any {
		openErr = fmt.Errorf("indexeddb: open failed: %s", request.Get("error").Call("toString").String())
		close(ch)
		return nil
	})

	request.Set("onupgradeneeded", onUpgrade)
	request.Set("onsuccess", onSuccess)
	request.Set("onerror", onError)

	<-ch
	onUpgrade.Release()
	onSuccess.Release()
	onError.Release()

	if openErr != nil {
		return nil, openErr
	}
	return &IDBFS{db: database}, nil
}

// ---------------------------------------------------------------------------
// IDB transaction helpers
// ---------------------------------------------------------------------------

func (f *IDBFS) idbGet(path string) (js.Value, error) {
	tx := f.db.Call("transaction", "files", "readonly")
	store := tx.Call("objectStore", "files")
	req := store.Call("get", path)
	return awaitIDBRequest(req)
}

func (f *IDBFS) idbPut(record js.Value) error {
	tx := f.db.Call("transaction", "files", "readwrite")
	store := tx.Call("objectStore", "files")
	req := store.Call("put", record)
	_, err := awaitIDBRequest(req)
	return err
}

func (f *IDBFS) idbDelete(path string) error {
	tx := f.db.Call("transaction", "files", "readwrite")
	store := tx.Call("objectStore", "files")
	req := store.Call("delete", path)
	_, err := awaitIDBRequest(req)
	return err
}

// makeRecord builds a JS object suitable for storing in the "files" object store.
func makeRecord(path string, data []byte, isDir bool, mode fs.FileMode, modTime time.Time) js.Value {
	rec := js.Global().Get("Object").New()
	rec.Set("path", path)
	if data != nil {
		rec.Set("data", goSliceToJS(data).Get("buffer"))
	} else {
		rec.Set("data", js.Null())
	}
	rec.Set("isDir", isDir)
	rec.Set("mode", int(mode))
	rec.Set("modTime", float64(modTime.UnixMilli()))
	return rec
}

// ---------------------------------------------------------------------------
// FS implementation
// ---------------------------------------------------------------------------

func (f *IDBFS) OpenFile(name string, flag int, perm fs.FileMode) (quarrydb.File, error) {
	name = filepath.Clean(name)

	f.mu.Lock()
	defer f.mu.Unlock()

	result, err := f.idbGet(name)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}

	exists := !result.IsUndefined() && !result.IsNull()

	if !exists {
