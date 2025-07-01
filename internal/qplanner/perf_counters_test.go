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
	qpPerf.indexNextNs.Store(101)
	qpPerf.fetchNextCalls.Store(13)
	qpPerf.fetchYields.Store(9)
	qpPerf.fetchNextNs.Store(202)
	qpPerf.fetchLookupNs.Store(303)
	qpPerf.fetchParseNs.Store(404)
	qpPerf.filterNextCalls.Store(17)
	qpPerf.filterYields.Store(10)
	qpPerf.filterNextNs.Store(505)
	qpPerf.filterEvalNs.Store(606)

	s := snapshotPerfCounters()
	assert.Equal(t, uint64(11), s.IndexNextCalls)
