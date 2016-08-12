package simd

import (
	"github.com/xavier34s/QuarryDB/v2/internal/simd/asm"
	"golang.org/x/sys/cpu"
)

// init selects the best amd64 kernel. Mirrors weaviate's distancer dispatch:
