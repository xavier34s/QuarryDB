package qplanner

import "sync/atomic"

// PerfCounters provides coarse-grained hot-path counters for planner iterators.
// Intended for local profiling and regression diagnosis.
type PerfCounters struct {
	IndexNextCalls uint64
	IndexYields    uint64
	IndexNextNs    uint64

	FetchNextCalls uint64
	FetchYields    uint64
	FetchNextNs    uint64
	FetchLookupNs  uint64
	FetchParseNs   uint64

	FilterNextCalls uint64
	FilterYields    uint64
	FilterNextNs    uint64
	FilterEvalNs    uint64
}

var qpPerf struct {
	enabled atomic.Bool

	indexNextCalls atomic.Uint64
	indexYields    atomic.Uint64
	indexNextNs    atomic.Uint64

	fetchNextCalls atomic.Uint64
	fetchYields    atomic.Uint64
	fetchNextNs    atomic.Uint64
	fetchLookupNs  atomic.Uint64
	fetchParseNs   atomic.Uint64

	filterNextCalls atomic.Uint64
	filterYields    atomic.Uint64
	filterNextNs    atomic.Uint64
	filterEvalNs    atomic.Uint64
}

func setPerfCountersEnabled(enabled bool) {
	qpPerf.enabled.Store(enabled)
}

func perfCountersEnabled() bool {
