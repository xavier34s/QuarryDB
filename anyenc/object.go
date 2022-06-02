package anyenc

import (
	"slices"
	"unsafe"
)

// Object represents an anyenc object
type Object struct {
	kvs []keyValue
}

// Visit calls visit func for every key-value pair
func (o *Object) Visit(visit func(k []byte, v *Value)) {
	for _, kv := range o.kvs {
		visit(s2b(kv.key), kv.value)
	}
}

// Get gets a value by key
func (o *Object) Get(key string) *Value {
	for _, kv := range o.kvs {
		if kv.key == key {
			return kv.value
		}
	}
