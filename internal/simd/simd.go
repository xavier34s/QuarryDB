// Package simd is quarrydb's single home for vector distance math.
//
// It wraps the vendored, hand-written SIMD kernels in internal/simd/asm
// (dot-product and L2 for amd64 AVX2/AVX512 and arm64 NEON/SVE, float32 and
// int8) behind a small, portable API. Runtime CPU dispatch happens once in an
// arch-specific init (dispatch_*.go); when no SIMD kernel is available — wasm,
// 386, or an x86 without AVX2 (e.g. pre-Haswell Ivy Bridge) — the pure-Go
// fallbacks in fallback.go are used, which beat a naive scalar loop.
//
// This package replaces the former github.com/viterin/vek/vek32 dependency,
// which was amd64+AVX2-only and fell back to slow portable Go on arm64.
package simd

import "math"

// dotImpl and l2Impl are the active kernels, selected once per process by the
// arch-specific init(). l2Impl returns the SQUARED L2 distance.
var (
	dotImpl     = dotScalar
	l2Impl      = l2Scalar
	dotFBImpl   = dotFloatByteScalar
	accelerated bool
	// acceleratedFB reports whether a SIMD float×byte kernel (not the fallback)
	// is active. Separate from accelerated because not every arch that has a
	// float32 kernel also has the byte kernel wired here.
	acceleratedFB bool
)

// DotFloatByte returns the inner product of a float32 vector q and a byte vector
// u, where each byte is interpreted as an UNSIGNED value 0..255 (matching the
// vendored weaviate kernels). Callers using offset-binary int8 storage recover
// the signed dot via scale·(DotFloatByte(q,u) − 128·Σq); see internal/vindex.
func DotFloatByte(q []float32, u []byte) float32 { return dotFBImpl(q, u) }

// AcceleratedFloatByte reports whether a SIMD float×byte kernel is active (false
// on the pure-Go fallback path, and on arches where it is not wired).
func AcceleratedFloatByte() bool { return acceleratedFB }
