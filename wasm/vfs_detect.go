//go:build js && wasm

package main

import (
	"io/fs"
	"syscall/js"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
)

// VFS backend name constants.
const (
	VFSBackendOPFS      = "opfs"
	VFSBackendIndexedDB = "indexeddb"
	VFSBackendMemory    = "memory"
)

// DetectVFS detects the best available storage backend for the current
// browser environment, configures quarrydb's VFS hook, and returns the
// backend name. Detection priority:
//
//  1. OPFS (Origin Private File System) — requires Web Worker context
//  2. IndexedDB — universal persistent fallback
//  3. MemFS — in-memory, no persistence (always available)
//
// Must be called before quarrydb.Open. Subsequent OS operations panic
// under wasm if this is not called first.
func DetectVFS() string {
	console := js.Global().Get("console")
	log := func(msg string) {
		if !console.IsUndefined() && !console.IsNull() {
			console.Call("log", "[quarrydb-vfs] "+msg)
		}
	}

	if hasOPFS() {
		opfs, err := InitOPFS()
		if err == nil {
			log("using OPFS backend (persistent, high-performance)")
			setBackendFuncs(opfs)
			return VFSBackendOPFS
		}
		log("OPFS detected but init failed: " + err.Error())
	}
