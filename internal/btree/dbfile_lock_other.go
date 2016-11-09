//go:build !unix && !windows

package btree

// Single-process stubs for targets without a usable cross-process file lock
// (wasm/js). These platforms run with InProcess=true forced (db.go via
