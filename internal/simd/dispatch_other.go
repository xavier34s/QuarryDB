//go:build !amd64 && !arm64

package simd

// On every other platform (wasm/js, 386, ...) there is no vendored SIMD kernel,
