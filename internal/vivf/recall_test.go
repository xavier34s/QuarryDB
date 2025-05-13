package vivf

import (
	"encoding/binary"
	"math"
	"os"
	"slices"

	"github.com/xavier34s/QuarryDB/v2/internal/simd"
)

// readF32 / readI32 mirror the ASV_VBENCH export format used by
// internal/vindex/bulk_real_test.go: LE uint32 n, uint32 width, then row-major data.
func readF32(path string) ([][]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint32(b[0:]))
	d := int(binary.LittleEndian.Uint32(b[4:]))
	out := make([][]float32, n)
	off := 8
	for i := 0; i < n; i++ {
		row := make([]float32, d)
		for j := 0; j < d; j++ {
			row[j] = math.Float32frombits(binary.LittleEndian.Uint32(b[off:]))
			off += 4
		}
		out[i] = row
	}
	return out, nil
}

func readI32(path string) ([][]int32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	n := int(binary.LittleEndian.Uint32(b[0:]))
	w := int(binary.LittleEndian.Uint32(b[4:]))
	out := make([][]int32, n)
	off := 8
	for i := 0; i < n; i++ {
		row := make([]int32, w)
		for j := 0; j < w; j++ {
			row[j] = int32(binary.LittleEndian.Uint32(b[off:]))
