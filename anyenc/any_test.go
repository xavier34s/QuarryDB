package anyenc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAppendAnyValue(t *testing.T) {
	var values = []any{
		"string",
		nil,
		false,
		true,
		uint8(1),
