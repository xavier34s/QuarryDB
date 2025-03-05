//go:build js && wasm

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall/js"
	"time"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
)

// OPFSFS implements a filesystem using the Origin Private File System (OPFS) browser API.
// It must be used in a Web Worker context where synchronous access handles are
// available.
type OPFSFS struct {
	root js.Value // FileSystemDirectoryHandle for the OPFS root
}

// InitOPFS creates an OPFSFS by obtaining the OPFS root directory via
// navigator.storage.getDirectory().
func InitOPFS() (*OPFSFS, error) {
	storage := js.Global().Get("navigator").Get("storage")
	promise := storage.Call("getDirectory")
	root, err := awaitPromise(promise)
	if err != nil {
		return nil, fmt.Errorf("opfs: get root directory: %w", err)
	}
	return &OPFSFS{root: root}, nil
}

// getDirectoryHandle traverses directory segments starting from root,
// optionally creating them. Returns the final directory handle.
func (o *OPFSFS) getDirectoryHandle(path string, create bool) (js.Value, error) {
	segments := splitPathSegments(path)
	dir := o.root
	for _, seg := range segments {
		opts := js.Global().Get("Object").New()
		opts.Set("create", create)
		promise := dir.Call("getDirectoryHandle", seg, opts)
		next, err := awaitPromise(promise)
		if err != nil {
			if !create && isJSNotFound(err) {
				return js.Value{}, os.ErrNotExist
			}
			return js.Value{}, fmt.Errorf("opfs: getDirectoryHandle(%q): %w", seg, err)
		}
		dir = next
	}
	return dir, nil
}

// getParentAndBase splits a path into the parent directory handle and the
// base filename. The parent directories are optionally created.
func (o *OPFSFS) getParentAndBase(name string, createParent bool) (js.Value, string, error) {
	name = filepath.Clean(name)
	dir := filepath.Dir(name)
	base := filepath.Base(name)
	parent, err := o.getDirectoryHandle(dir, createParent)
	if err != nil {
		return js.Value{}, "", err
	}
	return parent, base, nil
}

// OpenFile opens (or creates) a file in OPFS and returns a sync access handle
// wrapped as an quarrydb.File.
func (o *OPFSFS) OpenFile(name string, flag int, perm fs.FileMode) (quarrydb.File, error) {
	name = filepath.Clean(name)
	createFile := flag&os.O_CREATE != 0
