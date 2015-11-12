package vivf

import (
	"math"
	"math/rand"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// TestDistBytesMatchesDecode verifies the byte-kernel distance equals the
// decode-then-exactDist path for both metrics, across dims and the encode
// round-trip (offset-binary + stored sqnorm for L2).
func TestDistBytesMatchesDecode(t *testing.T) {
	t.Logf("AcceleratedFloatByte()=%v", simd.AcceleratedFloatByte())
	r := rand.New(rand.NewSource(7))
	for _, normalize := range []bool{true, false} {
		for _, dim := range []int{64, 100, 128, 768} {
			ix := &StoreIndex{dim: dim, normalize: normalize}
			l2 := !normalize
			scratch := make([]float32, dim)
