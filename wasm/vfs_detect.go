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
