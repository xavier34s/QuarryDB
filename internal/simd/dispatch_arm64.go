package simd

import (
	"github.com/xavier34s/QuarryDB/v2/internal/simd/asm"
	"golang.org/x/sys/cpu"
)

// init selects the best arm64 kernel: SVE when present, else NEON (ASIMD).
// Without ASIMD the pure-Go fallback stays active.
func init() {
	if cpu.ARM64.HasASIMD {
