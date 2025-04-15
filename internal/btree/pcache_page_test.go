package btree

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ===== pcache.go coverage =====

func TestPcacheFetchAndMakeDirty_Clean(t *testing.T) {
	pc := newPcache(4096, 100, true)

	// Create a clean page and release it (goes to LRU)
	pg := pc.create(1, 2)
	pc.release(pg)
	assert.Equal(t, 1, pc.nRecyclable)
	assert.False(t, pg.dirty)

	// fetch + makeDirty should fetch it, mark dirty, remove from LRU
	p := pc.fetch(1)
	require.NotNil(t, p)
	pc.makeDirty(p)
	assert.True(t, p.dirty)
	assert.Equal(t, 0, pc.nRecyclable)
	assert.Equal(t, 1, pc.nDirty)
	assert.Equal(t, p, pc.dirtyHead)
}

func TestPcacheFetchAndMakeDirty_AlreadyDirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	assert.True(t, pg.dirty)
	assert.Equal(t, 1, pc.nDirty)

	// fetch + makeDirty on already-dirty page should just pin it
	p := pc.fetch(1)
	require.NotNil(t, p)
	pc.makeDirty(p) // no-op since already dirty
	assert.True(t, p.dirty)
	assert.Equal(t, 1, pc.nDirty) // no double-count
}

func TestPcacheFetchAndMakeDirty_NotFound(t *testing.T) {
	pc := newPcache(4096, 100, true)

	// fetch on non-existent page should return nil
	p := pc.fetch(999)
	assert.Nil(t, p)
}

func TestPcacheFetchAndMakeDirty_MultipleDirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	// Create two clean pages
	pg1 := pc.create(1, 2)
	pc.release(pg1)
	pg2 := pc.create(2, 2)
	pc.release(pg2)

	// fetch + makeDirty both — second should chain in front of first
	p1 := pc.fetch(1)
	require.NotNil(t, p1)
	pc.makeDirty(p1)
	p2 := pc.fetch(2)
	require.NotNil(t, p2)
	pc.makeDirty(p2)

	assert.Equal(t, 2, pc.nDirty)
	// dirtyHead should be p2 (last inserted)
	assert.Equal(t, p2, pc.dirtyHead)
	assert.Equal(t, p1, pc.dirtyHead.next)
}

func TestPcacheEvictOne_SingleElement(t *testing.T) {
	pc := newPcache(4096, 1, true) // max 1 page

	// Create and release one clean page
	pg := pc.create(1, 2)
	pc.release(pg)
	assert.Equal(t, 1, pc.nRecyclable)
	assert.NotNil(t, pc.lruHead)
	assert.NotNil(t, pc.lruTail)

	// Creating a second page should evict the first (single element eviction)
	pg2 := pc.create(2, 2)
	require.NotNil(t, pg2)
	assert.Nil(t, pc.hashFind(1)) // page 1 evicted
	assert.Nil(t, pc.lruHead)     // LRU list empty
	assert.Nil(t, pc.lruTail)     // LRU list empty
	assert.Equal(t, 0, pc.nRecyclable)
	pc.release(pg2)
}

func TestPcacheEvictOne_EmptyLRU(t *testing.T) {
	pc := newPcache(4096, 100, true)

	// Manually call evictOne on empty LRU — should be no-op
	pc.evictOne() // lruHead == nil path
	assert.Nil(t, pc.lruHead)
}

func TestPcacheLruRemove_NotInLRU(t *testing.T) {
	// Test lruRemove on a page that is NOT in the LRU list.
	// Should be a no-op: nRecyclable stays at 0.
	pc := newPcache(4096, 100, true)

	// Create a page that is pinned (never released, so not in LRU)
	pg := pc.create(1, 2)
	assert.Equal(t, 0, pc.nRecyclable)

	// lruRemove on a page not in LRU should be a no-op
	pc.lruRemove(pg)
	assert.Equal(t, 0, pc.nRecyclable)
}

func TestPcacheLruRemove_Head(t *testing.T) {
	// Test removing the head of a multi-element LRU list.
	// With lruPrepend, most recently released is at HEAD.
	pc := newPcache(4096, 100, true)

	pg1 := pc.create(1, 2)
	pg2 := pc.create(2, 2)
	pg3 := pc.create(3, 2)
	pc.release(pg1) // LRU: HEAD -> pg1 -> TAIL
	pc.release(pg2) // LRU: HEAD -> pg2 -> pg1 -> TAIL
	pc.release(pg3) // LRU: HEAD -> pg3 -> pg2 -> pg1 -> TAIL
	assert.Equal(t, 3, pc.nRecyclable)

	// Remove head (pg3, most recently released)
	pc.lruRemove(pg3)
	assert.Equal(t, 2, pc.nRecyclable)
	assert.Equal(t, pg2, pc.lruHead)
	assert.Equal(t, pg1, pc.lruTail)
}

func TestPcacheLruRemove_Tail(t *testing.T) {
	// Test removing the tail of a multi-element LRU list.
	// With lruPrepend: release(pg1) then release(pg2) gives HEAD -> pg2 -> pg1 -> TAIL
	pc := newPcache(4096, 100, true)

	pg1 := pc.create(1, 2)
	pg2 := pc.create(2, 2)
	pc.release(pg1) // LRU: HEAD -> pg1 -> TAIL
	pc.release(pg2) // LRU: HEAD -> pg2 -> pg1 -> TAIL
	assert.Equal(t, 2, pc.nRecyclable)

	// Remove tail (pg1, least recently released)
	pc.lruRemove(pg1)
	assert.Equal(t, 1, pc.nRecyclable)
	assert.Equal(t, pg2, pc.lruHead)
	assert.Equal(t, pg2, pc.lruTail)
}

func TestPcacheLruRemove_Middle(t *testing.T) {
	pc := newPcache(4096, 100, true)

	// Create 3 pages and release them — all go to LRU
	// With lruPrepend: HEAD -> pgs[2] -> pgs[1] -> pgs[0] -> TAIL
	pgs := make([]*page, 3)
	for i := range pgs {
		pgs[i] = pc.create(uint32(i+1), 2)
	}
	for _, p := range pgs {
		pc.release(p)
	}
	assert.Equal(t, 3, pc.nRecyclable)

	// Remove the middle page (pgs[1])
	pc.lruRemove(pgs[1])
	assert.Equal(t, 2, pc.nRecyclable)
	assert.Equal(t, pgs[2], pc.lruHead)
	assert.Equal(t, pgs[0], pc.lruTail)
}

func TestPcacheNonPurgeable(t *testing.T) {
	// Non-purgeable cache (InMemory mode) should never evict
	pc := newPcache(4096, 2, false) // max 2 pages, not purgeable

	for i := uint32(1); i <= 5; i++ {
		pg := pc.create(i, 2)
		pc.release(pg)
	}

	// All 5 pages should still be present since cache is not purgeable
	assert.Equal(t, 5, pc.nPage)
}

func TestPcacheAppendDirtyPages(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg1 := pc.create(1, 2)
	pg2 := pc.create(2, 2)
	pc.makeDirty(pg1)
	pc.makeDirty(pg2)

	buf := make([]*page, 0, 5)
	result := pc.appendDirtyPages(buf)
	assert.Len(t, result, 2)
}

func TestPcacheFetch_Clean(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.release(pg)

	// fetch on a clean page: dirty=false
	p := pc.fetch(1)
	require.NotNil(t, p)
	assert.False(t, p.dirty)
}

func TestPcacheFetch_Dirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)
	pc.release(pg)

	// fetch on a dirty page: dirty=true
	p := pc.fetch(1)
	require.NotNil(t, p)
	assert.True(t, p.dirty)
}

func TestPcacheFetch_NotFound(t *testing.T) {
	pc := newPcache(4096, 100, true)

	p := pc.fetch(999)
	assert.Nil(t, p)
}

func TestPcacheCreateExistingDirty(t *testing.T) {
	pc := newPcache(4096, 100, true)

	pg := pc.create(1, 2)
	pc.makeDirty(pg)

	// create(1) again should return the same dirty page
	pg2 := pc.create(1, 2)
	assert.Equal(t, pg, pg2)
	assert.True(t, pg2.dirty)
}

// ===== page.go coverage =====

func TestGetCellOffsetSafe_OutOfBounds(t *testing.T) {
	pg := &page{
		pgno: 2,
		data: make([]byte, 20), // tiny buffer
		header: pageHeader{
			pageType:  pageTypeLeafIdx,
			cellCount: 100, // absurdly high to force OOB
		},
	}

	// With cellCount=100, requesting cell 99 would need base=8+99*2=206 > 20
	_, err := pg.getCellOffsetSafe(99)
	assert.ErrorIs(t, err, ErrCorrupt)

	// Even cell 0 — if data is too small for the cell pointer area
	pg2 := &page{
		pgno: 2,
		data: make([]byte, 5), // header is 8 bytes, so cell pointer area starts at 8 which is OOB
		header: pageHeader{
			pageType:  pageTypeLeafIdx,
			cellCount: 1,
		},
	}
	_, err = pg2.getCellOffsetSafe(0)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestGetCellOffsetSafe_Valid(t *testing.T) {
	pg := &page{
		pgno: 2,
		data: make([]byte, 4096),
		header: pageHeader{
			pageType:  pageTypeLeafIdx,
			cellCount: 2,
		},
	}
	// Set cell 0 offset to 3000
	base := pg.cellPointerOffset()
	binary.BigEndian.PutUint16(pg.data[base:], 3000)

	off, err := pg.getCellOffsetSafe(0)
	require.NoError(t, err)
	assert.Equal(t, uint16(3000), off)
}

func TestGetVarintSafe_EmptyBuffer(t *testing.T) {
	_, _, err := getVarintSafe([]byte{})
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestGetVarintSafe_SingleByte(t *testing.T) {
	v, n, err := getVarintSafe([]byte{42})
	require.NoError(t, err)
	assert.Equal(t, uint64(42), v)
	assert.Equal(t, 1, n)
}

func TestGetVarintSafe_TruncatedMultiByte(t *testing.T) {
	// A byte with high bit set indicates multi-byte varint.
	// If buffer only has one byte with high bit set, it's truncated.
	_, _, err := getVarintSafe([]byte{0x80})
	assert.ErrorIs(t, err, ErrCorrupt)

	// Two bytes where first has high bit, second also has high bit — needs more
	_, _, err = getVarintSafe([]byte{0x80, 0x80})
	assert.ErrorIs(t, err, ErrCorrupt)

	// Three continuation bytes but still truncated
	_, _, err = getVarintSafe([]byte{0x80, 0x80, 0x80})
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestGetVarintSafe_TruncatedNineByteVarint(t *testing.T) {
	// 8 continuation bytes need a 9th byte
	buf := []byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	_, _, err := getVarintSafe(buf)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestGetVarintSafe_NineByteVarint(t *testing.T) {
	// Write a 9-byte varint and read it back with getVarintSafe
	buf := make([]byte, 9)
	val := uint64(0xFFFFFFFFFFFFFFFF) // max uint64
	n := putVarint(buf, val)
	assert.Equal(t, 9, n)

	v, m, err := getVarintSafe(buf)
	require.NoError(t, err)
	assert.Equal(t, 9, m)
	assert.Equal(t, val, v)
}

func TestGetVarintSafe_TwoByteVarint(t *testing.T) {
	buf := make([]byte, 9)
	val := uint64(0x3FFF) // max 2-byte
	n := putVarint(buf, val)
	assert.Equal(t, 2, n)

	v, m, err := getVarintSafe(buf[:2])
	require.NoError(t, err)
	assert.Equal(t, 2, m)
	assert.Equal(t, val, v)
}

func TestLocalPayloadSize_SurplusExceedsMaxLocal(t *testing.T) {
	// We need surplus > maxLocal, which triggers the minLocal return path.
	// maxLocal = ((usableSize - 12) * 64 / 255) - 23
	// minLocal = ((usableSize - 12) * 32 / 255) - 23
	// surplus = minLocal + (totalPayload - minLocal) % ovflUsable

	usableSize := 4096
	maxLocal := maxLocalPayload(usableSize)
	minLocal := minLocalPayload(usableSize)
	ovflUsable := overflowPageUsable(usableSize)

	// We need: surplus = minLocal + (totalPayload - minLocal) % ovflUsable > maxLocal
	// So (totalPayload - minLocal) % ovflUsable > maxLocal - minLocal
	// Pick totalPayload such that remainder is large enough
	// maxLocal - minLocal = ((usableSize-12) * 32 / 255) = about 512 for 4096 usable
	diff := maxLocal - minLocal
	// We want (totalPayload - minLocal) % ovflUsable > diff
	// Let totalPayload = minLocal + ovflUsable - 1 + maxLocal + 1
	// This way remainder = ovflUsable - 1 + maxLocal + 1 - ovflUsable * k
	// Actually, let's just pick: totalPayload = maxLocal + 1 + (ovflUsable - diff + maxLocal)
	// Simpler: just find a value empirically

	// surplus = minLocal + (tp - minLocal) % ovflUsable
	// We want surplus > maxLocal, i.e., (tp - minLocal) % ovflUsable > diff
	// ovflUsable = 4092, diff = maxLocal - minLocal ~ 512
	// Pick (tp - minLocal) % ovflUsable = diff + 1
	totalPayload := minLocal + diff + 1 + ovflUsable
	result := localPayloadSize(totalPayload, usableSize)
	// surplus = minLocal + (totalPayload - minLocal) % ovflUsable
	// = minLocal + (diff + 1 + ovflUsable) % ovflUsable
	// = minLocal + diff + 1
	// = maxLocal + 1 > maxLocal, so should return minLocal
	assert.Equal(t, minLocal, result)
}

func TestLocalPayloadSize_SurplusWithinMaxLocal(t *testing.T) {
	usableSize := 4096
	maxLocal := maxLocalPayload(usableSize)

	// totalPayload exactly at maxLocal boundary
	result := localPayloadSize(maxLocal, usableSize)
	assert.Equal(t, maxLocal, result)

	// totalPayload just over maxLocal
	result = localPayloadSize(maxLocal+1, usableSize)
	// surplus should be within maxLocal in most cases
	assert.True(t, result > 0)
	assert.True(t, result <= maxLocal)
}

func TestLocalPayloadSize_UnderMaxLocal(t *testing.T) {
	usableSize := 4096
	// Small payload that fits entirely
	result := localPayloadSize(100, usableSize)
	assert.Equal(t, 100, result)
}

func TestContentAreaOffset_CellContentOffZero(t *testing.T) {
	// When cellContentOff == 0 and usableSize != 65536, the page is corrupt:
	// valid non-65536 pages store usableSize (never 0) in the cell content
	// offset, matching SQLite allocateSpace() (btree.c:1855-1863).
	pg := &page{
		pgno: 2,
		data: make([]byte, 4096),
		header: pageHeader{
			pageType:       pageTypeLeafIdx,
			cellContentOff: 0,
			cellCount:      0,
		},
	}
	_, err := pg.contentAreaOffset(4096)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestContentAreaOffset_CellContentOffZero65536(t *testing.T) {
	// When cellContentOff == 0 and usableSize == 65536, top = 65536
	pg := &page{
		pgno: 2,
		data: make([]byte, 65536),
		header: pageHeader{
			pageType:       pageTypeLeafIdx,
			cellContentOff: 0,
			cellCount:      0,
		},
	}
	off, err := pg.contentAreaOffset(65536)
	require.NoError(t, err)
	assert.Equal(t, 65536, off)
}

func TestContentAreaOffset_TopTooLarge(t *testing.T) {
	pg := &page{
		pgno: 2,
		data: make([]byte, 4096),
		header: pageHeader{
			pageType:       pageTypeLeafIdx,
			cellContentOff: 5000, // > usableSize
			cellCount:      0,
		},
	}
	_, err := pg.contentAreaOffset(4096)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestContentAreaOffset_TopLessThanGap(t *testing.T) {
	pg := &page{
		pgno: 2,
		data: make([]byte, 4096),
		header: pageHeader{
			pageType:       pageTypeLeafIdx,
			cellContentOff: 5, // less than headerSize(8) + 0 cells = 8
			cellCount:      0,
		},
	}
	_, err := pg.contentAreaOffset(4096)
	assert.ErrorIs(t, err, ErrCorrupt)
}

// ===== shm.go coverage (inProcessShm) =====

func TestInProcessShm_LockSharedWhenExclusive(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	// Acquire exclusive lock
	require.NoError(t, s.lock(0, lockExclusive))

	// Trying to acquire shared lock should return ErrBusy
	err := s.lock(0, lockShared)
	assert.ErrorIs(t, err, ErrBusy)

	// Unlock exclusive
	require.NoError(t, s.unlock(0, lockExclusive))
}

func TestInProcessShm_LockExclusiveWhenShared(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	// Acquire shared lock
	require.NoError(t, s.lock(0, lockShared))

	// Trying to acquire exclusive lock should return ErrBusy
	err := s.lock(0, lockExclusive)
	assert.ErrorIs(t, err, ErrBusy)

	// Unlock shared
	require.NoError(t, s.unlock(0, lockShared))
}

func TestInProcessShm_LockExclusiveWhenExclusive(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	require.NoError(t, s.lock(0, lockExclusive))

	// Trying to acquire exclusive again should return ErrBusy (state=-1, != 0)
	err := s.lock(0, lockExclusive)
	assert.ErrorIs(t, err, ErrBusy)

	require.NoError(t, s.unlock(0, lockExclusive))
}

func TestInProcessShm_LockInvalidSlot(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	err := s.lock(-1, lockShared)
	assert.Error(t, err)

	err = s.lock(lockSlotCount, lockShared)
	assert.Error(t, err)

	err = s.lock(999, lockExclusive)
	assert.Error(t, err)
}

func TestInProcessShm_UnlockInvalidSlot(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	err := s.unlock(-1, lockShared)
	assert.Error(t, err)

	err = s.unlock(lockSlotCount, lockExclusive)
	assert.Error(t, err)
}

func TestInProcessShm_UnlockSharedWhenZero(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	// unlock shared when state is 0 — should be no-op (state stays 0)
	err := s.unlock(0, lockShared)
	require.NoError(t, err)
	// state should still be 0
	assert.Equal(t, 0, s.mu[0].state)
}

func TestInProcessShm_UnlockExclusiveWhenNotExclusive(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	// unlock exclusive when state is 0 — should be no-op
	err := s.unlock(0, lockExclusive)
	require.NoError(t, err)
	assert.Equal(t, 0, s.mu[0].state)

	// Lock shared and try unlock exclusive — should be no-op (state > 0, not -1)
	require.NoError(t, s.lock(0, lockShared))
	err = s.unlock(0, lockExclusive)
	require.NoError(t, err)
	assert.Equal(t, 1, s.mu[0].state) // still shared
}

func TestInProcessShm_MultipleSharedLocks(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	require.NoError(t, s.lock(0, lockShared))
	require.NoError(t, s.lock(0, lockShared))
	require.NoError(t, s.lock(0, lockShared))

	assert.Equal(t, 3, s.mu[0].state)

	require.NoError(t, s.unlock(0, lockShared))
	assert.Equal(t, 2, s.mu[0].state)

	require.NoError(t, s.unlock(0, lockShared))
	require.NoError(t, s.unlock(0, lockShared))
	assert.Equal(t, 0, s.mu[0].state)
}

func TestInProcessShm_RegionCreateAndGet(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	// Getting non-existent region without create should fail
	_, err := s.region(0, false)
	assert.Error(t, err)

	// Create region 0
	r0, err := s.region(0, true)
	require.NoError(t, err)
	assert.Len(t, r0, shmRegionSize)

	// Getting existing region without create should succeed
	r0b, err := s.region(0, false)
	require.NoError(t, err)
	assert.Equal(t, r0, r0b)

	// Create region 2 (skipping region 1)
	r2, err := s.region(2, true)
	require.NoError(t, err)
	assert.Len(t, r2, shmRegionSize)

	// Region 1 was not created
	_, err = s.region(1, false)
	assert.Error(t, err)
}

func TestInProcessShm_Close(t *testing.T) {
	s := newHeapShm().(*inProcessShm)

	_, err := s.region(0, true)
	require.NoError(t, err)

	require.NoError(t, s.close(false))
	assert.Nil(t, s.regions)
}

// ===== shm_mmap.go coverage =====

func TestMmapShm_NewPlatformShm(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	require.NotNil(t, s)
	require.NoError(t, s.close(false))
}

func TestMmapShm_NewPlatformShm_BadPath(t *testing.T) {
	// Path to a non-existent directory should fail
	_, err := newPlatformShm("/nonexistent/dir/test.shm")
	assert.Error(t, err)
}

func TestMmapShm_RegionCreateAndAccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)

	// Create region 0
	r0, err := s.region(0, true)
	require.NoError(t, err)
	assert.Len(t, r0, shmRegionSize)

	// Access existing region
	r0b, err := s.region(0, false)
	require.NoError(t, err)
	assert.Equal(t, len(r0), len(r0b))

	// Create region 2 (gaps are OK)
	r2, err := s.region(2, true)
	require.NoError(t, err)
	assert.Len(t, r2, shmRegionSize)
}

func TestMmapShm_RegionNoCreate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)

	// Getting non-existent region without create should fail
	_, err = s.region(0, false)
	assert.Error(t, err)
}

func TestMmapShm_LockUnlock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)

	// Shared lock and unlock
	require.NoError(t, s.lock(0, lockShared))
	require.NoError(t, s.unlock(0, lockShared))

	// Exclusive lock and unlock
	require.NoError(t, s.lock(0, lockExclusive))
	require.NoError(t, s.unlock(0, lockExclusive))
}

func TestMmapShm_LockInvalidSlot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)

	err = s.lock(-1, lockShared)
	assert.Error(t, err)

	err = s.lock(lockSlotCount, lockExclusive)
	assert.Error(t, err)
}

func TestMmapShm_UnlockInvalidSlot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)

	err = s.unlock(-1, lockShared)
	assert.Error(t, err)

	err = s.unlock(lockSlotCount, lockExclusive)
	assert.Error(t, err)
}

func TestMmapShm_LockAllSlots(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.shm")

	s, err := newPlatformShm(path)
	require.NoError(t, err)
	defer s.close(false)
