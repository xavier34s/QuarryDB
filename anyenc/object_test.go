package anyenc

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestObject_Get(t *testing.T) {
	a := &Arena{}
	obj := a.NewObject()
	obj.Set("k", a.NewNumberInt(1))
	obj.Set("k", a.NewNumberInt(2))
	assert.Equal(t, 2, obj.GetInt("k"))
}

func TestObject_Len(t *testing.T) {
	a := &Arena{}
