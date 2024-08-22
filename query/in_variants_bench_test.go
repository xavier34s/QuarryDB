package query

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
	"testing"
	"unsafe"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// Benchmarks comparing three In-set representations (PERF-1 case 3 design
// probe; variant 2 is the live implementation):
//
//  1. mapString — the original: one heap string per key, map set, IndexBounds
//     sorts per call.
//  2. arenaMap — arena-interned unsafe.String keys + map set + pre-sorted
//     bounds (current NewInValue).
//  3. arenaSorted — no map at all: sorted interned keys only; Ok is a binary
//     search. Would be an API break (drops the public Values map).

// --- variant 1: original ---

type inV1 struct{ values map[string]struct{} }

func newInV1(values ...*anyenc.Value) inV1 {
	m := make(map[string]struct{}, len(values))
	for _, v := range values {
		m[string(v.MarshalTo(nil))] = struct{}{}
	}
	return inV1{values: m}
}

func (e inV1) ok(probe []byte) bool {
	_, ok := e.values[string(probe)]
	return ok
}

func (e inV1) indexBounds() Bounds {
	result := make(Bounds, 0, len(e.values))
	for val := range e.values {
		b := []byte(val)
		result = append(result, Bound{Start: b, End: b, StartInclude: true, EndInclude: true})
	}
	return result.SortAndMerge()
}

// --- variant 3: sorted arena, binary search, no map ---

type inV3 struct{ sorted []string }

func newInV3(values ...*anyenc.Value) inV3 {
	var arena []byte
	sorted := make([]string, 0, len(values))
	for _, v := range values {
		start := len(arena)
		arena = v.MarshalTo(arena)
		span := arena[start:]
		sorted = append(sorted, unsafe.String(unsafe.SliceData(span), len(span)))
	}
	slices.Sort(sorted)
	return inV3{sorted: slices.Compact(sorted)}
}

func (e inV3) ok(probe []byte) bool {
	_, found := slices.BinarySearchFunc(e.sorted, probe, func(s string, b []byte) int {
		return bytes.Compare(unsafe.Slice(unsafe.StringData(s), len(s)), b)
