package qplanner

import (
	"fmt"
	"time"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/btree"
	"github.com/xavier34s/QuarryDB/v2/query"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// FilterIter takes docIds from an upstream iterator, fetches the document
// from the data namespace, and applies a filter predicate.
// It reuses upstream cached DocParsed when available (e.g. from FetchIter),
// and caches its own parsed result in Plan.DocParsed to avoid double-fetch.
type FilterIter struct {
	Source Iterator
	Data   *CursorSource
	Filter query.Filter
	Buf    *syncpool.DocBuffer
	Plan   *Plan // set by BuildPlan to cache fetched doc values
}

func (it *FilterIter) Next() (key []byte, docId []byte, multiKey bool, err error) {
	perf := perfCountersEnabled()
	var start time.Time
	if perf {
		start = time.Now()
		qpPerf.filterNextCalls.Add(1)
	}
	defer func() {
		if perf {
			qpPerf.filterNextNs.Add(uint64(time.Since(start).Nanoseconds()))
			if docId != nil {
				qpPerf.filterYields.Add(1)
			}
		}
	}()

	for {
		// The previous row's accepted document must not survive into this
		// iteration: a source that never repopulates the slot (CoverIter has no
		// FetchIter beneath it) would otherwise have the filter below evaluate
		// the PREVIOUS row's document — accepting every subsequent row and
		// handing a stale doc to SortIter/Doc(). Only a same-row producer
		// (FetchIter, which runs inside Source.Next below) may fill it.
		if it.Plan != nil {
			it.Plan.DocParsed = nil
		}
		key, docId, multiKey, err = it.Source.Next()
		if err != nil || docId == nil {
			return nil, nil, false, err
		}

		var doc *anyenc.Value
		if it.Plan != nil && it.Plan.DocParsed != nil {
			// Reuse parsed value from upstream FetchIter
