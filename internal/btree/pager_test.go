package btree

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ============================================================
// walPageChecksum — 0% coverage
// ============================================================

func TestWalPageChecksum(t *testing.T) {
	data := make([]byte, 4096)
	copy(data, "test page data for checksum")
	got := walPageChecksum(data)
	assert.Equal(t, crc32.ChecksumIEEE(data), got)

	// Different data produces different checksum
	data2 := make([]byte, 4096)
	copy(data2, "different page data")
	got2 := walPageChecksum(data2)
	assert.NotEqual(t, got, got2)
}

// ============================================================
// pagerError — 0% coverage
// ============================================================

func TestPagerError(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Start a read + write transaction
	maxFrame, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(maxFrame)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Dirty a page
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)

	// Trigger pagerError
	p.pagerError()

	// State should be back to open (pagerError transitions to open)
	assert.Equal(t, int32(pagerOpen), p.state.Load())

	// writerCache dirty pages should be cleared
	assert.Equal(t, 0, p.writerCache.nDirty)
	assert.Empty(t, p.savepoints)

	p.endRead(slot)
}

// ============================================================
// tryCheckpoint — 0% coverage
// ============================================================

func TestTryCheckpoint(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Write some data so there are WAL frames
	maxFrame, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(maxFrame)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	copy(pg.data[dbHeaderSize:], "some data")
	p.releasePage(pg)

	_, _, _, err = p.commit(true, false)
	require.NoError(t, err)
	p.endRead(slot)

	// Now call tryCheckpoint
	err = p.tryCheckpoint()
	require.NoError(t, err)

	// Auto-checkpoint should backfill and then restart WAL when possible.
	assert.Equal(t, uint32(0), p.wal.nFrame.Load())
}

// ============================================================
// getPageReader — 66.7% coverage (needs pgno=0 path)
// ============================================================

func TestReadPageMVCC_InvalidPage(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.getPageReader(0, 0, nil)
	assert.ErrorIs(t, err, ErrInvalidPage)
}

func TestReadPageMVCC_ValidPage(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Write data so page 1 exists in WAL
	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)
	_, _, _, err = p.commit(true, false)
	require.NoError(t, err)
	p.endRead(slot)

	// Now do an MVCC read
	mf2, slot2, err := p.beginRead()
	require.NoError(t, err)
	pg2, err := p.getPageReader(1, mf2, nil)
	require.NoError(t, err)
	p.releasePage(pg2)
	p.endRead(slot2)
}

// ============================================================
// beginRead — pagerError state path (73.3% coverage)
// ============================================================

func TestBeginRead_PagerErrorState(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Force pager error state temporarily
	p.state.Store(int32(pagerError))
	_, _, err := p.beginRead()
	assert.ErrorIs(t, err, ErrCorrupt)
	// Restore
	p.state.Store(int32(pagerOpen))
}

// ============================================================
// beginWrite — writerCache initialization (85.7%)
// ============================================================

func TestBeginWrite_InitializesWritePages(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)

	// writerCache is initialized after beginWrite
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	assert.NotNil(t, p.writerCache)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// freePage — various branches (71.7% coverage)
// ============================================================

func TestFreePage_InvalidPageZero(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	assert.ErrorIs(t, p.freePage(0), ErrInvalidPage)
	assert.ErrorIs(t, p.freePage(1), ErrInvalidPage)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestFreePage_OutOfBounds(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Page beyond db size
	assert.ErrorIs(t, p.freePage(999), ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestFreePage_NotInWriterState(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	assert.ErrorIs(t, p.freePage(2), ErrReadOnly)
}

func TestFreePage_CorruptTrunkPage(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate pages so we have something to free
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)

	// Free pg3 -> becomes trunk
	require.NoError(t, p.freePage(pg3.pgno))

	// Set trunk pgno beyond db size to trigger corrupt
	p.header.FirstFreelistPg = 999
	assert.ErrorIs(t, p.freePage(pg2.pgno), ErrCorrupt)

	p.header.FirstFreelistPg = pg3.pgno // restore
	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestFreePage_CorruptLeafCount(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate and free some pages to create a trunk
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	pg4, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)
	p.releasePage(pg4)

	require.NoError(t, p.freePage(pg4.pgno))

	// Corrupt the trunk page's leaf count
	trunkPg := p.writerCache.hashFind(pg4.pgno)
	if trunkPg != nil {
		binary.BigEndian.PutUint32(trunkPg.data[4:8], uint32(99999)) // corrupt leaf count
	}

	err = p.freePage(pg3.pgno)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestFreePage_BecomesNewTrunk(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate pages
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)

	// Free when no existing trunk => becomes trunk
	require.NoError(t, p.freePage(pg2.pgno))
	assert.Equal(t, pg2.pgno, p.header.FirstFreelistPg)
	assert.Equal(t, uint32(1), p.header.TotalFreelistPgs)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestFreePage_TrunkFullNewTrunk(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate many pages (enough to fill a trunk)
	maxLeaves := p.freelistMaxLeaves()
	pages := make([]*page, 0, maxLeaves+3)
	for i := 0; i < maxLeaves+3; i++ {
		pg, err := p.allocatePage()
		require.NoError(t, err)
		pages = append(pages, pg)
		p.releasePage(pg)
	}

	// Free first page to create trunk
	require.NoError(t, p.freePage(pages[0].pgno))
	firstTrunk := p.header.FirstFreelistPg

	// Free enough pages to fill the trunk's leaves
	for i := 1; i <= maxLeaves; i++ {
		require.NoError(t, p.freePage(pages[i].pgno))
	}

	// Next free should create a new trunk (trunk is full)
	require.NoError(t, p.freePage(pages[maxLeaves+1].pgno))
	assert.NotEqual(t, firstTrunk, p.header.FirstFreelistPg)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// allocateFromFreelist — various branches (79.3%)
// ============================================================

func TestAllocateFromFreelist_EmptyFreelist(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrInvalidPage)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_CorruptTrunk(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	p.header.FirstFreelistPg = 999 // out of bounds
	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// TestFreelistAggregateCountCorruptionGuard verifies the upfront aggregate
// freelist-count corruption guard, mirroring C allocateBtreePage
// (btree.c:6538-6542): if the recorded freelist page count (page-1 offset 36,
// header.TotalFreelistPgs) is >= the DB page count (dbSize), the whole
// allocation is rejected with ErrCorrupt before the trunk is consulted.
func TestFreelistAggregateCountCorruptionGuard(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Nonzero freelist head so the trunk-path guard is reached, with a
	// recorded freelist count >= the DB page count (impossible for any
	// legitimate state, since every freelist page is a real page counted
	// within dbSize).
	p.header.FirstFreelistPg = 1
	p.header.TotalFreelistPgs = p.dbSize.Load()

	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_CorruptLeafCount(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate and free to create freelist
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	require.NoError(t, p.freePage(pg2.pgno))

	// Corrupt leaf count on trunk
	trunkPg := p.writerCache.hashFind(p.header.FirstFreelistPg)
	if trunkPg != nil {
		binary.BigEndian.PutUint32(trunkPg.data[4:8], uint32(99999))
	}

	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_CorruptLeafPgno(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Create freelist: trunk with one leaf
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)
	require.NoError(t, p.freePage(pg2.pgno))
	require.NoError(t, p.freePage(pg3.pgno))

	// Corrupt the leaf pgno in trunk
	trunkPgno := p.header.FirstFreelistPg
	trunkPg := p.writerCache.hashFind(trunkPgno)
	if trunkPg != nil {
		leafCount := binary.BigEndian.Uint32(trunkPg.data[4:8])
		if leafCount > 0 {
			// Set last leaf to invalid page number
			binary.BigEndian.PutUint32(trunkPg.data[8+(leafCount-1)*4:], 0) // pgno < 2
		}
	}

	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_CorruptNextTrunk(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Create trunk with no leaves
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	require.NoError(t, p.freePage(pg2.pgno))

	// Corrupt next trunk pointer
	trunkPg := p.writerCache.hashFind(p.header.FirstFreelistPg)
	if trunkPg != nil {
		binary.BigEndian.PutUint32(trunkPg.data[0:4], 999) // bad next trunk
	}

	_, err = p.allocateFromFreelist(0)
	assert.ErrorIs(t, err, ErrCorrupt)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_PopLeafWithHasContent(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate pages
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)

	// Free pg2 (creates trunk), free pg3 (adds as leaf with hasContent)
	require.NoError(t, p.freePage(pg2.pgno))
	require.NoError(t, p.freePage(pg3.pgno))

	// pg3 should have hasContent=true
	assert.True(t, p.getHasContent(pg3.pgno))

	// Allocate from freelist: should use getWritablePage for hasContent pages
	allocated, err := p.allocateFromFreelist(0)
	require.NoError(t, err)
	assert.Equal(t, pg3.pgno, allocated.pgno)
	p.releasePage(allocated)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_PopLeafWithSavepoint(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate and free pages to create freelist
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)
	require.NoError(t, p.freePage(pg2.pgno))
	require.NoError(t, p.freePage(pg3.pgno))

	// Clear hasContent so we go through the savepoint path
	clear(p.hasContent)

	// Create a savepoint
	_, err = p.savepoint()
	require.NoError(t, err)

	// Allocate from freelist with active savepoint
	allocated, err := p.allocateFromFreelist(0)
	require.NoError(t, err)
	p.releasePage(allocated)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestAllocateFromFreelist_UseTrunkItself(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate and free one page (becomes trunk with 0 leaves)
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	require.NoError(t, p.freePage(pg2.pgno))
	assert.Equal(t, pg2.pgno, p.header.FirstFreelistPg)

	// Allocate from freelist: should use the trunk page itself
	allocated, err := p.allocateFromFreelist(0)
	require.NoError(t, err)
	assert.Equal(t, pg2.pgno, allocated.pgno)
	p.releasePage(allocated)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// getPageReader — various branches (80.6%)
// ============================================================

func TestReadPageUncached_ReadFromDisk(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Read page 1 from disk (no WAL frames)
	pg, err := p.getPageReader(1, 0, nil)
	require.NoError(t, err)
	p.releasePage(pg)
}

func TestReadPageUncached_PageBeyondDbSize(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Page 999 > dbSize(1), so it's zero-filled (not an error)
	pg, err := p.getPageReader(999, 0, nil)
	require.NoError(t, err)
	p.releasePage(pg)

	// Page 1 is within dbSize and exists in file -> read from disk
	pg2, err := p.getPageReader(1, 0, nil)
	require.NoError(t, err)
	p.releasePage(pg2)
}

func TestReadPageUncached_InMemoryFallback(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, false)
	p.inProcess = true
	p.inMemory = true
	require.NoError(t, p.open())
	defer p.close()

	// In memory mode, getPageReader falls back to pcache
	pg, err := p.getPageReader(1, 0, nil)
	require.NoError(t, err)
	p.releasePage(pg)
}

// TestGetPage_BeyondDbSizeZeroesStaleDiskBytes is the regression test for
// drift-5 (getPageWriter Reads Disk Before Checking dbSize). It plants stale,
// physically-present, non-zero bytes in the DB file at a page number ABOVE the
// logical database size (the precise hazard of a since-truncated region whose
// physical ftruncate is deferred), then verifies all three getters
// (getPageWriter, getPageReader cache path, readTempPage via the nil-cache
// fallback) return a CLEAN ZEROED page rather than resurrecting the stale
// bytes. This matches C getPageNormal, which memset(0)s any page whose pgno
// exceeds pPager->dbSize without ever touching WAL or disk (pager.c:5590,5615).
//
// Before the fix these getters called readDBPage FIRST and only consulted
// dbSize afterward, so a physically-present out-of-bounds page returned its
// stale on-disk content. After the fix the upfront `pgno > bound` guard zeroes
// the page, so the test fails (sees 0xAB bytes) without the fix and passes with
// it.
func TestGetPage_BeyondDbSizeZeroesStaleDiskBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.db")
	p := newPager(path, 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Sanity: a freshly opened DB has dbSize 1 (page 1 only). The stale page
	// number sits well beyond that logical size.
	require.Equal(t, uint32(1), p.dbSize.Load())
	const stalePgno = uint32(7)

	// Physically grow the file and plant non-zero stale bytes at stalePgno,
	// WITHOUT bumping dbSize. mmap is disabled in this harness (mmapSize==0),
	// so readDBPage uses ReadAt and will see these bytes if it is ever reached.
	stale := make([]byte, p.pageSize)
	for i := range stale {
		stale[i] = 0xAB
	}
	off := int64(stalePgno-1) * int64(p.pageSize)
	_, err := p.file.WriteAt(stale, off)
	require.NoError(t, err)

	allZero := func(t *testing.T, pg *page) {
		t.Helper()
		for i, b := range pg.data {
			require.Zerof(t, b, "page byte %d should be zero (got 0x%02X); stale disk bytes leaked", i, b)
		}
		require.Equal(t, pageHeader{}, pg.header, "page header should be zero-value")
	}

	// (A) getPageWriter: writer bounds on p.dbSize.
	pgW, err := p.getPageWriter(stalePgno, 0)
	require.NoError(t, err)
	allZero(t, pgW)
	// Drop it from the writer cache so the reader paths below don't short-
	// circuit on a cache hit — we want each getter's own upfront guard tested.
	p.writerCache.clear()

	// (C) getPageReader cache path: bounds on readerDbSizeBound(cache). With an
	// unset cache.dbSize the bound degrades to p.dbSize (==1), so stalePgno is
	// out of bounds. beginRead establishes the read snapshot.
	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	cache := newPcache(int(p.pageSize), 50, true)
	pgR, err := p.getPageReader(stalePgno, mf, cache)
	require.NoError(t, err)
	allZero(t, pgR)

	// (B) readTempPage via getPageReader's nil-cache fallback (uncached path).
	pgT, err := p.getPageReader(stalePgno, mf, nil)
	require.NoError(t, err)
	allZero(t, pgT)
	p.releasePage(pgT)

	p.endRead(slot)
}

// ============================================================
// getPageAt — various branches (91.9%)
// ============================================================

func TestGetPageAt_InvalidPage(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.getPageWriter(0, 0)
	assert.ErrorIs(t, err, ErrInvalidPage)
}

func TestGetPageAt_InMemoryNullFile(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, false)
	p.inProcess = true
	p.inMemory = true
	require.NoError(t, p.open())
	defer p.close()

	// Page 1 should be in cache (initNewDB puts it there for InMemory)
	pg, err := p.getPageWriter(1, 0)
	require.NoError(t, err)
	p.releasePage(pg)
}

// ============================================================
// getPageNoContent — branches (87.5%)
// ============================================================

func TestGetPageNoContent_InvalidPage(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.getPageNoContent(0)
	assert.ErrorIs(t, err, ErrInvalidPage)
}

// ============================================================
// allocatePage — branches (86.7%)
// ============================================================

func TestAllocatePage_NotInWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.allocatePage()
	assert.ErrorIs(t, err, ErrReadOnly)
}

// ============================================================
// releasePage — nil check (83.3%)
// ============================================================

func TestReleasePage_Nil(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Should not panic
	p.releasePage(nil)
}

// ============================================================
// commit — various branches (76.3%)
// ============================================================

func TestCommit_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, _, _, err := p.commit(false, false)
	assert.ErrorIs(t, err, ErrReadOnly)
}

func TestCommit_EmptyTransaction(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Commit with no changes
	nFrame, fcc, sc, err := p.commit(false, false)
	require.NoError(t, err)
	assert.Equal(t, uint32(0), nFrame) // no frames written
	_ = fcc
	_ = sc

	p.endRead(slot)
}

// TestCommit_FreedLeafWritesFrame: a dirty page freed as a freelist leaf is
// written at commit like any dirty page, as in SQLite's WAL mode (commit
// hands the whole dirty list to pagerWalFrames). A page grown in the same
// transaction has no other copy: without the frame it exists in neither
// the WAL nor the file, and a backup before the next checkpoint hits EOF.
func TestCommit_FreedLeafWritesFrame(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Allocate two dirty pages; free pg3 (becomes the trunk), then pg2 (a leaf).
	pg2, err := p.allocatePage()
	require.NoError(t, err)
	pg3, err := p.allocatePage()
	require.NoError(t, err)
	p.releasePage(pg2)
	p.releasePage(pg3)
	require.NoError(t, p.freePage(pg3.pgno))
	require.NoError(t, p.freePage(pg2.pgno))

	_, _, _, err = p.commit(true, false)
	require.NoError(t, err)
	frames := map[uint32]uint32{}
	for _, pgno := range []uint32{pg2.pgno, pg3.pgno} {
		frame, err := p.wal.index.get(pgno, p.wal.nFrame.Load(), p.wal.index.liveMinFrame())
		require.NoError(t, err)
		frames[pgno] = frame
	}
	// Release the read slot before asserting: a failed assertion runs the
	// deferred close, which waits for the slot.
	p.endRead(slot)
	for pgno, frame := range frames {
		require.NotZero(t, frame, "page %d has a WAL frame after commit", pgno)
	}
}

func TestPagerCommit_SchemaChanged(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Make a change
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)

	oldSC := p.header.SchemaCookie
	_, _, newSC, err := p.commit(true, true)
	require.NoError(t, err)
	assert.Equal(t, oldSC+1, newSC)
	p.endRead(slot)
}

// ============================================================
// rollback — branches (93.3%)
// ============================================================

func TestRollback_NotInWriterState(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Rollback when not in writer state should be no-op
	require.NoError(t, p.rollback())
}

func TestRollback_FromErrorState(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Set error state directly
	p.state.Store(int32(pagerError))

	require.NoError(t, p.rollback())
	assert.Equal(t, int32(pagerOpen), p.state.Load())
	p.endRead(slot)
}

// ============================================================
// savepoint — branches (87.5%)
// ============================================================

func TestSavepoint_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.savepoint()
	assert.ErrorIs(t, err, ErrReadOnly)
}

// ============================================================
// rollbackToSavepoint — branches (96.6%)
// ============================================================

func TestRollbackToSavepoint_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	err := p.rollbackToSavepoint(0)
	assert.ErrorIs(t, err, ErrReadOnly)
}

func TestRollbackToSavepoint_InvalidID(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	err = p.rollbackToSavepoint(-1)
	assert.ErrorIs(t, err, ErrInvalidSavepoint)
	err = p.rollbackToSavepoint(0)
	assert.ErrorIs(t, err, ErrInvalidSavepoint)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// releaseSavepoint — branches (92.3%)
// ============================================================

func TestReleaseSavepoint_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	err := p.releaseSavepoint(0)
	assert.ErrorIs(t, err, ErrReadOnly)
}

func TestReleaseSavepoint_InvalidID(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	err = p.releaseSavepoint(-1)
	assert.ErrorIs(t, err, ErrInvalidSavepoint)
	err = p.releaseSavepoint(0)
	assert.ErrorIs(t, err, ErrInvalidSavepoint)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

func TestReleaseSavepoint_MergeToParent(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Create two savepoints
	sp0, err := p.savepoint()
	require.NoError(t, err)

	// Modify page
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)

	sp1, err := p.savepoint()
	require.NoError(t, err)
	_ = sp0
	_ = sp1

	// Modify again
	pg2, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg2)

	// Release sp1 -> merges to sp0
	require.NoError(t, p.releaseSavepoint(1))
	assert.Len(t, p.savepoints, 1)

	// Release sp0
	require.NoError(t, p.releaseSavepoint(0))
	assert.Len(t, p.savepoints, 0)

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// writeOverflowChain — branches (92.3%)
// ============================================================

func TestWriteOverflowChain_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.writeOverflowChain(make([]byte, 100))
	assert.ErrorIs(t, err, ErrReadOnly)
}

// ============================================================
// readOverflowChainAt — branches (93.1%)
// ============================================================

func TestReadOverflowChainInternal_CorruptPageNumbers(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// pgno=0 ends the chain before any of the 100 requested bytes are read:
	// a premature terminator. Mirrors C accessPayload's post-loop completeness
	// check (btree.c:5327-5330) -> SQLITE_CORRUPT_PAGE.
	err := p.readOverflowChainAt(0, make([]byte, 100), 0)
	assert.ErrorIs(t, err, ErrCorrupt)

	// pgno=0 with a zero-length request is a complete read (nothing requested).
	err = p.readOverflowChainAt(0, nil, 0)
	assert.NoError(t, err)

	// pgno=1 -> 1 < 2 -> ErrCorrupt
	err = p.readOverflowChainAt(1, make([]byte, 100), 0)
	assert.ErrorIs(t, err, ErrCorrupt)

	// pgno=999 -> 999 > dbSize(1) -> ErrCorrupt
	err = p.readOverflowChainAt(999, make([]byte, 100), 0)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestReadOverflowChainMVCC(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// Write an overflow chain
	data := make([]byte, 5000) // bigger than page
	for i := range data {
		data[i] = byte(i % 256)
	}
	firstPg, err := p.writeOverflowChain(data)
	require.NoError(t, err)

	_, _, _, err = p.commit(true, false)
	require.NoError(t, err)
	p.endRead(slot)

	// Read back with MVCC path
	mf2, slot2, err := p.beginRead()
	require.NoError(t, err)
	buf := make([]byte, len(data))
	err = p.readOverflowChainReader(firstPg, buf, mf2, nil)
	require.NoError(t, err)
	assert.Equal(t, data, buf)
	p.endRead(slot2)
}

// ============================================================
// freeOverflowChain — branches (85.7%)
// ============================================================

func TestFreeOverflowChain_CorruptPageNumbers(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))

	// pgno < 2 should return ErrCorrupt
	err = p.freeOverflowChain(0)
	require.NoError(t, err) // pgno=0 terminates immediately

	err = p.freeOverflowChain(1)
	assert.ErrorIs(t, err, ErrCorrupt) // pgno=1 is < 2

	err = p.freeOverflowChain(999)
	assert.ErrorIs(t, err, ErrCorrupt) // pgno > dbSize

	require.NoError(t, p.rollback())
	p.endRead(slot)
}

// ============================================================
// readHeaderCounters — branches (89.3%)
// ============================================================

func TestReadHeaderCounters_InProcess(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	fcc, sc, err := p.readHeaderCounters(0)
	require.NoError(t, err)
	assert.Equal(t, p.header.FileChangeCount, fcc)
	assert.Equal(t, p.header.SchemaCookie, sc)
}

func TestReadHeaderCounters_FromFile(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = false
	require.NoError(t, p.open())
	defer p.close()

	fcc, sc, err := p.readHeaderCounters(0)
	require.NoError(t, err)
	_ = fcc
	_ = sc
}

func TestReadHeaderCounters_InMemoryNoWAL(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, false)
	p.inProcess = true
	p.inMemory = true
	require.NoError(t, p.open())
	defer p.close()

	// No WAL frames -> should read from pcache or header
	fcc, sc, err := p.readHeaderCounters(0)
	require.NoError(t, err)
	_ = fcc
	_ = sc
}

func TestReadHeaderCounters_WithWALFrames(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// Write a transaction so WAL has page 1
	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)
	_, _, _, err = p.commit(true, true)
	require.NoError(t, err)
	p.endRead(slot)

	// Now readHeaderCounters should find page 1 in WAL
	mf2, slot2, err := p.beginRead()
	require.NoError(t, err)
	fcc, sc, err := p.readHeaderCounters(mf2)
	require.NoError(t, err)
	assert.Greater(t, fcc, uint32(0))
	_ = sc
	p.endRead(slot2)
}

// ============================================================
// readWalFrameData — branches (85.7%)
// ============================================================

func TestReadWalFrameData_InMemory(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, false)
	p.inProcess = true
	p.inMemory = true
	require.NoError(t, p.open())
	defer p.close()

	// Write data
	mf, slot, err := p.beginRead()
	require.NoError(t, err)
	p.walMaxFrame.Store(mf)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	pg, err := p.getWritablePage(1)
	require.NoError(t, err)
	p.releasePage(pg)
	_, _, _, err = p.commit(true, false)
	require.NoError(t, err)
	p.endRead(slot)

	// Read frame data
	buf := make([]byte, dbHeaderSize)
	err = p.readWalFrameData(1, buf)
	require.NoError(t, err)

	// Invalid frame
	err = p.readWalFrameData(999, buf)
	assert.ErrorIs(t, err, ErrWALCorrupt)
}

func TestReadWalFrameData_NilFile(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	// When file-based WAL has no frames, trying to read from a non-existent
	// frame should fail
	buf := make([]byte, dbHeaderSize)
	err := p.readWalFrameData(1, buf)
	// This should error since WAL has 0 frames
	assert.Error(t, err)
}

// ============================================================
// getWritablePage — branches (95.8%)
// ============================================================

func TestGetWritablePage_NotWriter(t *testing.T) {
	dir := t.TempDir()
	p := newPager(filepath.Join(dir, "test.db"), 4096, 100, true)
	p.inProcess = true
	require.NoError(t, p.open())
	defer p.close()

	_, err := p.getWritablePage(1)
	assert.ErrorIs(t, err, ErrReadOnly)
}

// ============================================================
// WAL: DefaultBusyTimeout — branches (68.4%)
// ============================================================

func TestDefaultBusyTimeout_NilForZero(t *testing.T) {
	h := DefaultBusyTimeout(0)
	assert.Nil(t, h)

	h = DefaultBusyTimeout(-1 * time.Second)
	assert.Nil(t, h)
}

func TestDefaultBusyTimeout_SmallTimeout(t *testing.T) {
	h := DefaultBusyTimeout(5 * time.Millisecond)
	require.NotNil(t, h)

	// First call: delay=1ms, prior=0 -> 0+1 <= 5 -> true
	assert.True(t, h(0))
	// Second call: delay=2ms, prior=1 -> 1+2=3 <= 5 -> true
	assert.True(t, h(1))
	// Third call: delay=5ms, prior=3 -> 3+5=8 > 5 -> delay=5-3=2 > 0 -> true
	assert.True(t, h(2))
}

func TestDefaultBusyTimeout_ExceedsTimeout(t *testing.T) {
	h := DefaultBusyTimeout(1 * time.Millisecond)
	require.NotNil(t, h)

	// First call: delay=1ms, prior=0 -> 0+1=1 <= 1 -> true
	assert.True(t, h(0))
	// Second call: delay=2ms, prior=1 -> 1+2=3 > 1 -> delay=1-1=0 <= 0 -> false
	assert.False(t, h(1))
}

func TestDefaultBusyTimeout_LargeCount(t *testing.T) {
	// When count >= len(delays), use last delay/total
	h := DefaultBusyTimeout(500 * time.Millisecond)
	require.NotNil(t, h)

	// count=12 should use the repeat delay (100ms)
	assert.True(t, h(12))
	assert.True(t, h(13))
}

// ============================================================
// walBusyLock — branches (80%)
// ============================================================

func TestWalBusyLock_NilHandler(t *testing.T) {
	dir := t.TempDir()
	idx, err := newWalIndex(filepath.Join(dir, "test.shm"), true)
	require.NoError(t, err)
	defer idx.close(false)

	// Lock slot
	require.NoError(t, idx.lock(0, lockExclusive))

	// Try to lock again with nil handler — should return ErrBusy
	err = walBusyLock(idx, nil, 0, lockExclusive)
	assert.ErrorIs(t, err, ErrBusy)

	require.NoError(t, idx.unlock(0, lockExclusive))
}

func TestWalBusyLock_HandlerReturnsFalse(t *testing.T) {
	dir := t.TempDir()
	idx, err := newWalIndex(filepath.Join(dir, "test.shm"), true)
	require.NoError(t, err)
	defer idx.close(false)

	require.NoError(t, idx.lock(0, lockExclusive))

	called := 0
	handler := func(count int) bool {
		called++
		return false // give up immediately
	}

	err = walBusyLock(idx, handler, 0, lockExclusive)
	assert.ErrorIs(t, err, ErrBusy)
	assert.Equal(t, 1, called)

	require.NoError(t, idx.unlock(0, lockExclusive))
}

// ============================================================
// WAL: walChecksum — short data branch (96.6%)
// ============================================================

func TestWalChecksum_ShortData(t *testing.T) {
	// Less than 8 bytes -> returns s1, s2 unchanged
	s1, s2 := walChecksum(make([]byte, 4), 10, 20)
	assert.Equal(t, uint32(10), s1)
	assert.Equal(t, uint32(20), s2)

	s1, s2 = walChecksum(nil, 5, 6)
	assert.Equal(t, uint32(5), s1)
	assert.Equal(t, uint32(6), s2)
}

// ============================================================
// walChecksumNative — short data branch (90.9%)
// ============================================================

func TestWalChecksumNative_ShortData(t *testing.T) {
	s1, s2 := walChecksumNative(make([]byte, 4), 10, 20)
	assert.Equal(t, uint32(10), s1)
	assert.Equal(t, uint32(20), s2)
}

// ============================================================
// newWalIndex — mmap path (90.9%)
// ============================================================

func TestNewWalIndex_PlatformShm(t *testing.T) {
	dir := t.TempDir()
	idx, err := newWalIndex(filepath.Join(dir, "test.shm"), false)
	require.NoError(t, err)
	require.NoError(t, idx.close(false))
}

// ============================================================
