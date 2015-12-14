package anyenc

import (
	"encoding/binary"
	"math"

	"golang.org/x/exp/constraints"
)

// AppendFloat64 encodes float64 as bytes that will be correctly comparable with byte.Compare
func AppendFloat64(b []byte, f float64) []byte {
	bits := math.Float64bits(f)
	n := len(b)
	bytes := binary.BigEndian.AppendUint64(b, bits)
