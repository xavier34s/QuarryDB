package anyencutil

import (
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEqual_ObjectID(t *testing.T) {
	a := &anyenc.Arena{}
	id := anyenc.NewObjectID()

	assert.True(t, Equal(a.NewObjectID(id), a.NewObjectID(id)))
	assert.False(t, Equal(a.NewObjectID(id), a.NewObjectID(anyenc.NewObjectID())),
		"distinct objectIDs must not compare equal")
}

