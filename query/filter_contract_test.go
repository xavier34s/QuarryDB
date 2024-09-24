package query

import (
	"sync"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// These tests pin the package-level filter contract (see docs/query-filter-contract.md):
//
//  1. A filter is built once and may be shared by any number of queries running
//     concurrently. Ok and IndexBounds take no locks, so they must not mutate
//     filter state, and bound bytes returned by IndexBounds must tolerate the
//     planner's bound-extension appends (AdjustBoundsForNonUnique,
//     padReverseBounds) without writing into shared filter memory.
//  2. Ok with a warm per-query DocBuffer is alloc-free.

// filterZoo covers every Filter implementation reachable from ParseCondition.
const filterZoo = `{
	"a": {"$in": [1, 2, 3]},
	"b": {"$gte": 10, "$lte": 20},
	"c": "test",
	"d": {"$ne": 5},
	"e": {"$nin": [7, 8]},
	"g": {"$all": [1, 2]},
	"h": {"$exists": true},
	"i": {"$type": "number"},
	"j": {"$regex": "^pre"},
	"k": {"$size": 2},
	"$or": [{"l": 1}, {"l": {"$gt": 100}}],
	"$nor": [{"m": "x"}],
	"n": {"$not": {"$eq": 3}},
	"vf": {"$eq": {"$vector": [1, 2]}},
	"vt": {"$type": "vectorF32"},
	"vk": {"$knn": {"$query": [1, 2], "$k": 3}},
	"$text": {"$search": "hello"}
}`
