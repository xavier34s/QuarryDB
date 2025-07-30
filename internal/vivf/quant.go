package vivf

import (
	"encoding/binary"
	"math"

	"github.com/xavier34s/QuarryDB/v2/internal/vecf"
)

// The cell store holds int8-quantized vectors instead of raw f32 — ~4× smaller
// on disk and in the page cache, which is the win on the cell scan. The format
// is per-vector symmetric scalar quantization with OFFSET-BINARY components, so
// the unsigned SIMD float×byte kernel can score a candidate straight from the
// bytes (no dequant) via the identity in StoreIndex.distBytes:
//
//	dot(q, x) = scale·(DotFloatByte(q, u) − 128·Σq),  where xᵢ = scale·(uᵢ − 128).
//
// Layout depends on the metric:
//
//	cosine (normalize):  [scale f32 LE][dim uint8]                 (4 + dim)
//	L2     (!normalize): [scale f32 LE][sqnorm f32 LE][dim uint8]  (8 + dim)
//
// L2 additionally stores sqnorm = ‖x‖² so ‖q−x‖² = ‖q‖² + sqnorm − 2·dot(q,x) can
// be computed from the same byte-dot kernel (cosine needs only the dot, since the
// stored vectors are unit-normalized). Offset-binary encode is the sign-bit flip
// `byte(q) ^ 0x80` (== q+128 mod 256); decode subtracts the bias back. This
// mirrors — and for L2 goes beyond — internal/vindex/quant.go.

// int8Bias is the offset-binary bias (see vecf.Int8Bias).
const int8Bias = vecf.Int8Bias

// int8RecordSize is the encoded size of one int8 record for the metric (L2
// carries an extra f32 squared-norm).
func int8RecordSize(dim int, l2 bool) int {
	if l2 {
		return 8 + dim
	}
	return 4 + dim
}

// encodeVecInt8 appends v's offset-binary int8 record to dst (reusing it) and
// returns it. When l2 is set the per-vector squared norm ‖x‖² is stored too.
func encodeVecInt8(dst []byte, v []float32, l2 bool) []byte {
	dst = append(dst[:0], 0, 0, 0, 0) // scale slot, back-patched below
	var scale float32
	if l2 {
		normSlot := len(dst)
