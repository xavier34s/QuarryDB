package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPerfCounters_ControlAndSnapshot(t *testing.T) {
	setPerfCountersEnabled(true)
	assert.True(t, perfCountersEnabled())

	qpPerf.indexNextCalls.Store(11)
	qpPerf.indexYields.Store(7)
