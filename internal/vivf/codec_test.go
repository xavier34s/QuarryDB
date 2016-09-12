package vivf

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

// legacyMetaHex is an IVF-SQ meta record as the last release with IVF-PQ
// encoded it (dim 8, nlist 4, m 4, assign 2, nprobe 3, cosine, int8, sq,
// count 10, nextLabel 12, reconBase 0.5, driftSum 1.5, driftN 3, buildCount
// 10, churn 2, build 42). The record this code writes for the same meta must
