package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/query"
)

// A forward (ascending-stored) tail must turn an exclusive Start into the
// enc(v)‖0xFF inclusive pad: entry keys are enc(v)‖suffix and the seek's
// byte-equality skip never removes them, so without the pad $gt v admits v.
func TestFinalizeIndexBounds_ForwardExclusiveStartPad(t *testing.T) {
	k := encNum(5)
	idx := &CBOIndex{
		Info:        &IndexInfo{FieldNames: []string{"a"}, Reverse: []bool{false}},
		Reverse:     []bool{false},
		BoundFields: 1,
	}

	t.Run("gt pads to inclusive 0xff", func(t *testing.T) {
		idx.Bounds = query.Bounds{{Start: k}}
