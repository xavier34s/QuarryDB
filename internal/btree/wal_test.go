package btree

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWALHeaderSerializeDeserialize(t *testing.T) {
	h := walHeader{
		magic:      walMagic,
		version:    walVersion,
		pageSize:   4096,
		checkpoint: 5,
		salt1:      0xdeadbeef,
		salt2:      0xcafebabe,
	}

	buf := make([]byte, walHeaderSize)
	h.serialize(buf)

	var h2 walHeader
	require.NoError(t, h2.deserialize(buf))
	assert.Equal(t, h.magic, h2.magic)
	assert.Equal(t, h.version, h2.version)
	assert.Equal(t, h.pageSize, h2.pageSize)
	assert.Equal(t, h.checkpoint, h2.checkpoint)
	assert.Equal(t, h.salt1, h2.salt1)
	assert.Equal(t, h.salt2, h2.salt2)
}

func TestWALHeaderNotSQLiteCompatible(t *testing.T) {
	assert.NotEqual(t, uint32(0x377f0682), walMagic)
	assert.NotEqual(t, uint32(3007000), walVersion)
}

func TestWALHeaderDeserializeCorrupt(t *testing.T) {
	var h walHeader

	// Too short
	assert.ErrorIs(t, h.deserialize(make([]byte, 10)), ErrWALCorrupt)

	// Wrong magic
	buf := make([]byte, walHeaderSize)
	binary.BigEndian.PutUint32(buf[0:4], 0x12345678)
	assert.ErrorIs(t, h.deserialize(buf), ErrWALCorrupt)

	// Bad checksum
	buf2 := make([]byte, walHeaderSize)
	binary.BigEndian.PutUint32(buf2[0:4], walMagic)
	binary.BigEndian.PutUint32(buf2[24:28], 0xbad)
	binary.BigEndian.PutUint32(buf2[28:32], 0xbad)
	assert.ErrorIs(t, h.deserialize(buf2), ErrWALCorrupt)
}

func TestWALChecksum(t *testing.T) {
	data := make([]byte, 16)
	binary.BigEndian.PutUint32(data[0:4], 1)
	binary.BigEndian.PutUint32(data[4:8], 2)
	binary.BigEndian.PutUint32(data[8:12], 3)
	binary.BigEndian.PutUint32(data[12:16], 4)

	s1, s2 := walChecksum(data, 0, 0)
	assert.NotEqual(t, uint32(0), s1)
	assert.NotEqual(t, uint32(0), s2)

	// Same data should produce same checksum
	s1b, s2b := walChecksum(data, 0, 0)
	assert.Equal(t, s1, s1b)
	assert.Equal(t, s2, s2b)

	// Different data should produce different checksum
	binary.BigEndian.PutUint32(data[0:4], 99)
	s1c, s2c := walChecksum(data, 0, 0)
	assert.NotEqual(t, s1, s1c)
	assert.NotEqual(t, s2, s2c)
}

func TestWALChecksumCumulative(t *testing.T) {
	data1 := make([]byte, 8)
	data2 := make([]byte, 8)
	binary.BigEndian.PutUint32(data1[0:4], 10)
	binary.BigEndian.PutUint32(data1[4:8], 20)
	binary.BigEndian.PutUint32(data2[0:4], 30)
	binary.BigEndian.PutUint32(data2[4:8], 40)

	// Cumulative: checksum data1 then data2
	s1, s2 := walChecksum(data1, 0, 0)
	s1, s2 = walChecksum(data2, s1, s2)

	// Should differ from checksum of data2 alone
	s1b, s2b := walChecksum(data2, 0, 0)
	assert.NotEqual(t, s1, s1b)
	assert.NotEqual(t, s2, s2b)
}

func TestWALFrameSerializeDeserialize(t *testing.T) {
	f := walFrame{
		pgno:      42,
		dbSize:    10,
		salt1:     0xaabbccdd,
		salt2:     0x11223344,
		checksum1: 0x55667788,
		checksum2: 0x99aabbcc,
	}

	buf := make([]byte, walFrameSize)
	f.serialize(buf)

	var f2 walFrame
	f2.deserialize(buf)
	assert.Equal(t, f.pgno, f2.pgno)
	assert.Equal(t, f.dbSize, f2.dbSize)
	assert.Equal(t, f.salt1, f2.salt1)
	assert.Equal(t, f.salt2, f2.salt2)
	assert.Equal(t, f.checksum1, f2.checksum1)
	assert.Equal(t, f.checksum2, f2.checksum2)
}

func TestWALOpenClose(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	w := newWal(path, 4096)
	require.NoError(t, w.open())
	require.NoError(t, w.close(false))

	// WAL file should exist
	_, err := os.Stat(path)
	require.NoError(t, err)
}

func TestWALWriteReadFrames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	w := newWal(path, 4096)
	require.NoError(t, w.open())

	// Acquire write lock
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)

	// Create test pages
	pg1 := &page{pgno: 1, data: make([]byte, 4096)}
	copy(pg1.data, "page1 data here")
	pg2 := &page{pgno: 2, data: make([]byte, 4096)}
	copy(pg2.data, "page2 data here")

	// Write frames with commit
	require.NoError(t, w.writeFrames([]*page{pg1, pg2}, true, 2))
	assert.Equal(t, uint32(2), w.nFrame.Load())
	assert.Equal(t, uint32(2), w.index.maxFrame.Load())

	// Read frame 1
	buf := make([]byte, 4096)
	require.NoError(t, w.readFrame(1, buf, nil, nil))
	assert.Equal(t, pg1.data, buf)

	// Read frame 2
	require.NoError(t, w.readFrame(2, buf, nil, nil))
	assert.Equal(t, pg2.data, buf)

	w.endWrite()
	require.NoError(t, w.close(false))
}

func TestWALReadFrameInvalid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	w := newWal(path, 4096)
	require.NoError(t, w.open())

	buf := make([]byte, 4096)
	assert.ErrorIs(t, w.readFrame(0, buf, nil, nil), ErrWALCorrupt)
	assert.ErrorIs(t, w.readFrame(999, buf, nil, nil), ErrWALCorrupt)

	require.NoError(t, w.close(false))
}

func TestWALWriteNoCommit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	w := newWal(path, 4096)
	require.NoError(t, w.open())
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)

	pg := &page{pgno: 1, data: make([]byte, 4096)}
	copy(pg.data, "uncommitted")

	// Write without commit
	require.NoError(t, w.writeFrames([]*page{pg}, false, 1))
	assert.Equal(t, uint32(1), w.nFrame.Load())
	// walIndex.maxFrame tracks highest frame set (used internally),
	// but the commit-visible maxFrame is only updated on commit.
	// The key behavior is that recovery will NOT replay uncommitted frames.
	assert.Equal(t, uint32(1), w.index.maxFrame.Load())

	w.endWrite()
	require.NoError(t, w.close(false))
}

func TestWALWriteEmptyFrames(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")
	w := newWal(path, 4096)
	require.NoError(t, w.open())
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)

	require.NoError(t, w.writeFrames(nil, true, 0))
	assert.Equal(t, uint32(0), w.nFrame.Load())

	w.endWrite()
	require.NoError(t, w.close(false))
}

func TestWALRecoveryCommitted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")

	// Write some committed data
	w := newWal(path, 4096)
	require.NoError(t, w.open())
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)

	pg := &page{pgno: 5, data: make([]byte, 4096)}
	copy(pg.data, "committed data")
	require.NoError(t, w.writeFrames([]*page{pg}, true, 5))

	w.endWrite()
	require.NoError(t, w.close(false))

	// Reopen and verify recovery
	w2 := newWal(path, 4096)
	require.NoError(t, w2.open())

	assert.Equal(t, uint32(1), w2.nFrame.Load())
	assert.Equal(t, uint32(5), w2.index.maxPage.Load())

	// Verify we can read the recovered frame
	buf := make([]byte, 4096)
	require.NoError(t, w2.readFrame(1, buf, nil, nil))
	assert.Equal(t, pg.data, buf)

	require.NoError(t, w2.close(false))
}

func TestWALRecoveryUncommittedTruncated(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")

	// Write committed + uncommitted frames
	w := newWal(path, 4096)
	require.NoError(t, w.open())
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)

	pg1 := &page{pgno: 1, data: make([]byte, 4096)}
	copy(pg1.data, "committed")
	require.NoError(t, w.writeFrames([]*page{pg1}, true, 1))

	pg2 := &page{pgno: 2, data: make([]byte, 4096)}
	copy(pg2.data, "uncommitted")
	require.NoError(t, w.writeFrames([]*page{pg2}, false, 2))

	w.endWrite()
	require.NoError(t, w.close(false))

	// Reopen - recovery should only see committed frame
	w2 := newWal(path, 4096)
	require.NoError(t, w2.open())

	assert.Equal(t, uint32(1), w2.nFrame.Load())
	assert.Equal(t, uint32(1), w2.index.maxPage.Load())

	// Frame for page 2 should not be in index
	frame := mustWiGet(t, w2.index, 2, w2.nFrame.Load())
	assert.Equal(t, uint32(0), frame)

	require.NoError(t, w2.close(false))
}

// TestWALRecoveryStopsAtPgnoZeroFrame verifies recovery halts at a frame whose
// page number is zero, even when its salt matches the WAL header and its
// checksum correctly continues the running chain. This mirrors SQLite's
// walDecodeFrame pgno==0 rejection (wal.c:1019-1024) and the walIndexRecover
// call-site termination (wal.c:1504-1505): the first invalid frame ends the
// scan, so only the prior committed frames are recovered.
func TestWALRecoveryStopsAtPgnoZeroFrame(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")

	const pageSize = 4096

	// Write one committed frame (page 5) via the normal API.
	w := newWal(path, pageSize)
	require.NoError(t, w.open())
	_, bwErr := w.beginWrite()
	require.NoError(t, bwErr)
	pg := &page{pgno: 5, data: make([]byte, pageSize)}
	copy(pg.data, "committed data")
	require.NoError(t, w.writeFrames([]*page{pg}, true, 5))
	w.endWrite()
	salt1, salt2 := w.header.salt1, w.header.salt2
	require.NoError(t, w.close(false))

	frameSize := int64(walFrameSize) + int64(pageSize)

	// Reconstruct the running checksum state after the first committed frame
	// exactly as recoverLocked does: seed from header words [0:24], then fold
	// in frame-header bytes [0:8] and the full page payload.
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.GreaterOrEqual(t, int64(len(contents)), walHeaderSize+frameSize)

	s1, s2 := walChecksum(contents[0:24], 0, 0)
	frame0 := contents[walHeaderSize : walHeaderSize+frameSize]
	s1, s2 = walChecksum(frame0[0:8], s1, s2)
	s1, s2 = walChecksum(frame0[walFrameSize:], s1, s2)

	// Hand-craft a second frame with pgno==0 but a matching salt and a checksum
	// that correctly continues the chain — so only the pgno==0 guard can reject
	// it. dbSize is set as a commit marker to prove recovery still stops here.
	var hdr [walFrameSize]byte
	binary.BigEndian.PutUint32(hdr[0:4], 0) // pgno == 0 (invalid frame)
	binary.BigEndian.PutUint32(hdr[4:8], 7) // dbSize commit marker
	binary.BigEndian.PutUint32(hdr[8:12], salt1)
	binary.BigEndian.PutUint32(hdr[12:16], salt2)
	data := make([]byte, pageSize)
	copy(data, "page-zero frame")
	cs1, cs2 := walChecksum(hdr[0:8], s1, s2)
	cs1, cs2 = walChecksum(data, cs1, cs2)
	binary.BigEndian.PutUint32(hdr[16:20], cs1)
	binary.BigEndian.PutUint32(hdr[20:24], cs2)

	f, err := os.OpenFile(path, os.O_WRONLY, 0666)
	require.NoError(t, err)
	off := walHeaderSize + frameSize
	_, err = f.WriteAt(hdr[:], off)
	require.NoError(t, err)
	_, err = f.WriteAt(data, off+walFrameSize)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	// Reopen — recovery must stop at the pgno==0 frame, recovering only the
	// first committed frame.
	w2 := newWal(path, pageSize)
	require.NoError(t, w2.open())

	assert.Equal(t, uint32(1), w2.nFrame.Load(), "recovery must stop at the pgno==0 frame")
	assert.Equal(t, uint32(5), w2.index.maxPage.Load())

	// The pgno==0 frame lives at frame index 2; it must not be indexed.
	assert.Equal(t, uint32(0), mustWiGet(t, w2.index, 0, w2.nFrame.Load()))

	// The prior committed frame is recoverable.
	buf := make([]byte, pageSize)
	require.NoError(t, w2.readFrame(1, buf, nil, nil))
	assert.Equal(t, pg.data, buf)

	require.NoError(t, w2.close(false))
}

func TestWALRecoveryCorruptHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.wal")

	// Write garbage to WAL file
	require.NoError(t, os.WriteFile(path, make([]byte, walHeaderSize+100), 0666))

	w := newWal(path, 4096)
	require.NoError(t, w.open()) // Should handle gracefully by resetting

	assert.Equal(t, uint32(0), w.nFrame.Load())
	require.NoError(t, w.close(false))
}

func TestWALIndexSetGet(t *testing.T) {
	dir := t.TempDir()
	shmPath := filepath.Join(dir, "test.shm")
	idx, err := newWalIndex(shmPath, false)
	require.NoError(t, err)
	defer idx.close(false)

	mustWiSet(t, idx, 1, 1)
	mustWiSet(t, idx, 2, 2)
	mustWiSet(t, idx, 1, 3) // Update page 1 to frame 3

	// Get with full visibility
	assert.Equal(t, uint32(3), mustWiGet(t, idx, 1, 10))
	assert.Equal(t, uint32(2), mustWiGet(t, idx, 2, 10))

	// Snapshot isolation: max frame limits visibility
	assert.Equal(t, uint32(0), mustWiGet(t, idx, 1, 0))
	assert.Equal(t, uint32(2), mustWiGet(t, idx, 2, 5))

	// Page 1 has frames [1, 3]. With maxFrame=2, we see frame 1 (latest <= 2).
	// With maxFrame >= 3, we see frame 3 (the newest version).
	assert.Equal(t, uint32(1), mustWiGet(t, idx, 1, 2)) // frame 1 <= maxFrame 2
	assert.Equal(t, uint32(3), mustWiGet(t, idx, 1, 3))

	// Non-existent page
	assert.Equal(t, uint32(0), mustWiGet(t, idx, 999, 100))
}

func TestWALIndexReset(t *testing.T) {
	dir := t.TempDir()
	shmPath := filepath.Join(dir, "test.shm")
	idx, err := newWalIndex(shmPath, false)
	require.NoError(t, err)
	defer idx.close(false)

	mustWiSet(t, idx, 1, 1)
	mustWiSet(t, idx, 2, 2)
	assert.Equal(t, uint32(2), idx.maxFrame.Load())

	idx.reset(false)
	assert.Equal(t, uint32(0), idx.maxFrame.Load())
	assert.Equal(t, uint32(0), mustWiGet(t, idx, 1, 100))
	assert.Equal(t, uint32(0), mustWiGet(t, idx, 2, 100))
}

// shmWriteCkptInfoForTest publishes both counters and every read-mark from the
// process-local mirrors — the safe composition of the single-word publishers,
// for round-trip tests. Production code must never bulk-write marks; see the
// invariant note above shmWriteNBackfill.
func shmWriteCkptInfoForTest(wi *walIndex) {
	wi.shmWriteNBackfill()
	wi.shmWriteNBackfillAttempted()
	for i := range wi.aReadMark {
		wi.shmWriteReadMark(i, wi.aReadMark[i].Load())
	}
}

func TestWALIndexWriteHeader(t *testing.T) {
	dir := t.TempDir()
	shmPath := filepath.Join(dir, "test.shm")
	idx, err := newWalIndex(shmPath, false)
	require.NoError(t, err)
	defer idx.close(false)

	idx.nBackfill.Store(5)
	require.NoError(t, idx.writeHeader(10, 20, 5, [2]uint32{}, [2]uint32{}))
	shmWriteCkptInfoForTest(idx)

	// Read back from shm region 0
