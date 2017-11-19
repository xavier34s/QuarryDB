package anyenc

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestObject_Get(t *testing.T) {
	a := &Arena{}
	obj := a.NewObject()
	obj.Set("k", a.NewNumberInt(1))
