package vivf

import (
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

// legacyMetaHex is an IVF-SQ meta record as the last release with IVF-PQ
// encoded it (dim 8, nlist 4, m 4, assign 2, nprobe 3, cosine, int8, sq,
