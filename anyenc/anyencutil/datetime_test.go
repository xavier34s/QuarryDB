package anyencutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

func TestEqual_DateTime(t *testing.T) {
	a := &anyenc.Arena{}
