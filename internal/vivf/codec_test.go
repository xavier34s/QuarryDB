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
// be these bytes: earlier releases keep reading what this one writes.
const legacyMetaHex = "010000000800000004000000040000000200000003000000010a000000000000000c000000000000000000e03f000000000000f83f03000000000000000a0000000000000002000000000000000000000001012a00000000000000"

func TestMetaRoundTrip(t *testing.T) {
	in := &meta{dim: 8, nlist: 4, pqM: 4, assign: 2, nprobe: 3, normalize: true,
		count: 10, nextLabel: 12, reconBase: 0.5, driftSum: 1.5, driftN: 3, buildCount: 10, churn: 2, build: 42}
	b := encodeMeta(in)
	require.Equal(t, legacyMetaHex, hex.EncodeToString(b))
