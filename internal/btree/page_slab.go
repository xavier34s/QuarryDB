package btree

// Page buffer allocation has two modes:
//
// 1. Default (no slab): Uses sync.Pool for page-sized []byte buffers, matching
//    SQLite's default malloc-based page cache allocation. Buffers are GC'd when
//    not in use. No memory pressure tracking.
//
// 2. Slab mode (opt-in per DB via UsePageSlab, after ConfigPageCache): Pre-allocates
//    one buffer of nPages pages and hands out page-sized slices of it. Modeled
//    after SQLite's pcache1.c slab allocator (pcache1_g struct, pcache1Alloc,
//    pcache1Free, pcache1UnderMemoryPressure). When the slab is exhausted,
//    overflow buffers come from the sync.Pool, then make(). UnderPressure
//    triggers admission control and immediate eviction.
//
// All page buffer allocation should go through allocPageBuffer/freePageBuffer,
// which dispatch to the appropriate mode.

import (
	"sync"
	"sync/atomic"
	"unsafe"
)

// pageSlab manages a pool of reusable []byte page buffers.
type pageSlab struct {
	mu            sync.Mutex
	freeList      [][]byte
	nTotal        int         // total buffers ever allocated (slab + overflow)
	nSlab         int         // number of pre-allocated slab buffers
	nOverflow     int         // number of overflow (heap) allocations
	pageSize      int         // immutable after Init; safe to read after initialized.Load() == true
	nReserve      int         // pressure threshold: len(freeList) < nReserve => under pressure
	underPressure atomic.Bool // true when free list is below reserve
	initialized   atomic.Bool // set last in Init(); acts as release barrier for pageSize
	slab          []byte      // backing array of the slab buffers; Put retains only slices of it
}

// globalPageSlab is the process-global singleton. Only initialized when slab
// mode is explicitly enabled via ConfigPageCache and opted into per DB with UsePageSlab.
var globalPageSlab pageSlab

// pageBufferPool is a sync.Pool for page-sized []byte buffers. Used as the
// default allocator when the slab is not configured.
var pageBufferPool sync.Pool

// pageBufferPoolSize tracks the page size that pageBufferPool is initialized for.
// 0 means uninitialized. Set via initPageBufferPool on first db.Open.
var pageBufferPoolSize atomic.Uint32

// initPageBufferPool sets the page buffer pool's page size. Returns an error
// if the pool was already initialized with a different size. All databases in
// a process must use the same page size. Call resetPageBufferPool() first if
// you need to switch page sizes (e.g., between tests).
func initPageBufferPool(pageSize uint32) error {
	for {
		cur := pageBufferPoolSize.Load()
		if cur == pageSize {
			return nil
		}
		if cur != 0 {
			return ErrPageBufferPoolSizeMismatch
		}
		if pageBufferPoolSize.CompareAndSwap(0, pageSize) {
			return nil
		}
	}
}

// resetPageBufferPool clears the page buffer pool and its size tracking.
// This allows re-initialization with a different page size.
// Must only be called when no databases are open (used in tests).
func resetPageBufferPool() {
	pageBufferPool = sync.Pool{}
	pageBufferPoolSize.Store(0)
}

// allocPageBuffer returns a page-sized buffer. useSlab is a local bool
// resolved once at pcache/pager creation time — no global reads on hot path.
func allocPageBuffer(pageSize int, useSlab bool) []byte {
	if useSlab {
