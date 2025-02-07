package vindex

import (
	"encoding/binary"
	"math"

	"github.com/xavier34s/QuarryDB/v2/internal/vecf"
)

// Quantization selects how vectors are stored in the :vec namespace. It is a
// pure storage choice: vectors are quantized on write and dequantized to
// float32 on read, so the graph, distance functions, and cross-process
// consistency are all unchanged — only the bytes on disk (and thus the page
// cache footprint) shrink.
type Quantization uint8

const (
	// QuantNone stores raw float32 vectors (dim*4 bytes), read zero-copy.
	QuantNone Quantization = iota
	// QuantInt8 stores a per-vector scale + int8 components (4+dim bytes), ~4x
	// smaller, at a small recall cost. Symmetric scalar quantization.
	QuantInt8
)

func (q Quantization) String() string {
	switch q {
	case QuantInt8:
