package vindex

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/stretchr/testify/require"
)

// reads the exported real dataset (from the consumer's ASV_COMPARE export).
func readF32(t *testing.T, path string) [][]float32 {
	b, err := os.ReadFile(path)
	require.NoError(t, err)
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
	return out
}

func readI32(t *testing.T, path string) [][]int32 {
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	n := int(binary.LittleEndian.Uint32(b[0:]))
	w := int(binary.LittleEndian.Uint32(b[4:]))
	out := make([][]int32, n)
	off := 8
	for i := 0; i < n; i++ {
		row := make([]int32, w)
		for j := 0; j < w; j++ {
			row[j] = int32(binary.LittleEndian.Uint32(b[off:]))
			off += 4
		}
		out[i] = row
	}
	return out
}

// TestBulkRealRecallDiag compares recall of per-insert vs sequential-bulk vs
// parallel-bulk (1 and N threads) on REAL embeddings, isolating algorithm-quality
// loss from concurrency-induced loss. Needs /tmp/vbench from the consumer export.
func TestBulkRealRecallDiag(t *testing.T) {
	dir := os.Getenv("ASV_VBENCH")
	if dir == "" {
		dir = "/tmp/vbench"
	}
	if _, err := os.Stat(filepath.Join(dir, "base.f32")); err != nil {
		t.Skip("no exported dataset at " + dir)
	}
	base := readF32(t, filepath.Join(dir, "base.f32"))
	queries := readF32(t, filepath.Join(dir, "query.f32"))
	gt := readI32(t, filepath.Join(dir, "gt.i32"))
	qidx := readI32(t, filepath.Join(dir, "qidx.i32"))[0]
	n, dim := len(base), len(base[0])
	const k = 10
	params := Params{Dim: dim, Metric: Cosine, EfSearch: 64, Quantization: QuantInt8}
