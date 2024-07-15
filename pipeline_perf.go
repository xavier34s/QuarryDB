package quarrydb

import (
	"sync/atomic"
	"time"

	"github.com/xavier34s/QuarryDB/v2/internal/qplanner"
)

// PipelinePerfCounters aggregates iterator and Doc() fallback profiling counters.
type PipelinePerfCounters struct {
	Planner qplanner.PerfCounters

	DocCalls          uint64
	DocParsedHits     uint64
	DocFallbacks      uint64
	DocFallbackSeekNs uint64
	DocFallbackParseNs uint64
}

var pipePerf struct {
	enabled            atomic.Bool
	docCalls           atomic.Uint64
	docParsedHits      atomic.Uint64
	docFallbacks       atomic.Uint64
	docFallbackSeekNs  atomic.Uint64
	docFallbackParseNs atomic.Uint64
}
