package simd

// Pure-Go distance kernels. These are the active implementations on platforms
// without a vendored SIMD kernel (wasm, 386, arm without NEON, x86 without
// AVX2). They are 4-way unrolled so the independent accumulators auto-vectorize
// on targets that can, and they measurably beat a naive single-accumulator loop
// (and beat vek's scalar fallback on no-AVX2 x86 — see vector/CROSS_HARDWARE.md).

// dotScalar is a 4-accumulator inner product.
func dotScalar(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	n := len(a)
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := s0 + s1 + s2 + s3
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

