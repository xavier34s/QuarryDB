package btree

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pgHdrOff returns the header offset for a page (100 for page 1, 0 otherwise).
func pgHdrOff(pg *page) int {
	if pg.pgno == 1 {
		return dbHeaderSize
	}
	return 0
}

// makeInteriorPage0 creates an interior page with cellCount=0 and given rightChild.
// The loop in searchInterior* is skipped (lo=0, hi=0), so post-loop checks
// for lo==0 are reachable without the binary search seeing any cells.
func makeInteriorPage0(pg *page, usableSize int) {
	clear(pg.data)
	pg.header.pageType = pageTypeIntIdx
	pg.header.cellCount = 0
	pg.header.cellContentOff = uint16(usableSize)
	pg.header.rightChild = 99
	pg.header.serialize(pg.data[pgHdrOff(pg):])
}

// =============================================================================
// searchLeafPage corruption tests (L477-494)
// =============================================================================

// TestSearchCorrupt_SearchLeaf_MultiByteValLenEndBeyondData covers L477-479:
// 1-byte keyLen (< 0x80 fast path), multi-byte valLen, end = keyStart + kl > dataLen.
func TestSearchCorrupt_SearchLeaf_MultiByteValLenEndBeyondData(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	err = bt.rebuildLeafPage(pg, []cellData{{key: []byte("a"), value: bytes.Repeat([]byte("v"), 200)}})
	require.NoError(t, err)

	// Craft cell near page end: [keyLen=50] [valLen=2-byte varint(200)]
	// keyStart = newOff+3, end = newOff+53 > dataLen when newOff = dataLen-5.
	dataLen := len(pg.data)
	newOff := dataLen - 5
	cpOff := pg.cellPointerOffset()
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(newOff))
	pg.data[newOff] = 50     // keyLen=50 (1-byte varint)
	pg.data[newOff+1] = 0x81 // valLen multi-byte start
	pg.data[newOff+2] = 0x48 // valLen terminator (200)

	_, _, serr := searchLeafPage(pg, []byte("a"))
	assert.ErrorIs(t, serr, ErrCorrupt)
	p.releasePage(pg)
}

// TestSearchCorrupt_SearchLeaf_KeyLenVarintError covers L484-486:
// Multi-byte keyLen varint (>= 0x80) that is truncated/unterminated.
func TestSearchCorrupt_SearchLeaf_KeyLenVarintError(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	bigKey := bytes.Repeat([]byte("k"), 200)
	err = bt.rebuildLeafPage(pg, []cellData{{key: bigKey, value: []byte("v")}})
	require.NoError(t, err)

	// Point cell pointer to last 2 bytes of page, both 0x80 (unterminated varint).
	cpOff := pg.cellPointerOffset()
	dataLen := len(pg.data)
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(dataLen-2))
	pg.data[dataLen-2] = 0x80
	pg.data[dataLen-1] = 0x80

	_, _, serr := searchLeafPage(pg, bigKey)
	assert.ErrorIs(t, serr, ErrCorrupt)
	p.releasePage(pg)
}

// TestSearchCorrupt_SearchLeaf_PosAfterKeyLenVarint covers L488-490:
// After decoding multi-byte keyLen varint, pos = off+kn >= dataLen.
func TestSearchCorrupt_SearchLeaf_PosAfterKeyLenVarint(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	bigKey := bytes.Repeat([]byte("k"), 200)
	err = bt.rebuildLeafPage(pg, []cellData{{key: bigKey, value: []byte("v")}})
	require.NoError(t, err)

	// 2-byte varint at dataLen-2: pos = (dataLen-2) + 2 = dataLen >= dataLen.
	cpOff := pg.cellPointerOffset()
	dataLen := len(pg.data)
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(dataLen-2))
	pg.data[dataLen-2] = 0x81
	pg.data[dataLen-1] = 0x00

	_, _, serr := searchLeafPage(pg, bigKey)
	assert.ErrorIs(t, serr, ErrCorrupt)
	p.releasePage(pg)
}

// TestSearchCorrupt_SearchLeaf_ValLenVarintAfterKeyLen covers L492-494:
// Multi-byte keyLen varint decodes OK but valLen varint is truncated.
func TestSearchCorrupt_SearchLeaf_ValLenVarintAfterKeyLen(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}

	bigKey := bytes.Repeat([]byte("k"), 200)
	err = bt.rebuildLeafPage(pg, []cellData{{key: bigKey, value: []byte("v")}})
	require.NoError(t, err)

	// 2-byte keyLen at dataLen-3, valid. valLen at dataLen-1 is 0x80 (truncated).
	cpOff := pg.cellPointerOffset()
	dataLen := len(pg.data)
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(dataLen-3))
	pg.data[dataLen-3] = 0x81
	pg.data[dataLen-2] = 0x00
	pg.data[dataLen-1] = 0x80

	_, _, serr := searchLeafPage(pg, bigKey)
	assert.ErrorIs(t, serr, ErrCorrupt)
	p.releasePage(pg)
}

// =============================================================================
// searchLeafWithOverflow corruption tests (L573-575, L597-599)
// =============================================================================

// TestSearchCorrupt_SearchLeafWithOverflow_KeyFitsLocallyEndBeyondData covers L573-575:
// Overflow cell where localKeyBytes == keyLen, end = payloadStart + localKeyBytes > dataLen.
func TestSearchCorrupt_SearchLeafWithOverflow_KeyFitsLocallyEndBeyondData(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}
	usableSize := bt.usablePageSize()
	maxLocal := maxLocalPayload(usableSize)

	// Need totalPayload > maxLocal but key fits locally (keyLen < nLocal).
	// Use keyLen=10, valLen=maxLocal+100. totalPayload = maxLocal+110.
	keyLen := 10
	valLen := maxLocal + 100
	shortKey := bytes.Repeat([]byte("k"), keyLen)
	bigVal := bytes.Repeat([]byte("v"), valLen)

	err = bt.rebuildLeafPage(pg, []cellData{{key: shortKey, value: bigVal}})
	require.NoError(t, err)

	// Craft cell near page end: valid varints, but payloadStart + keyLen > dataLen.
	// varint(keyLen=10) = 1 byte, varint(valLen) = 2 bytes (since valLen > 127).
	// payloadStart = newOff + 3. Need newOff + 3 + 10 > dataLen => newOff > dataLen - 13.
	dataLen := len(pg.data)
	newOff := dataLen - 12 // payloadStart = dataLen - 9, end = dataLen - 9 + 10 = dataLen + 1

	cpOff := pg.cellPointerOffset()
	binary.BigEndian.PutUint16(pg.data[cpOff:], uint16(newOff))
	pg.data[newOff] = byte(keyLen) // keyLen (1-byte varint)
	putVarint(pg.data[newOff+1:], uint64(valLen))

	_, _, serr := searchLeafWithOverflow(pg, shortKey, usableSize, p, 0, nil)
	assert.ErrorIs(t, serr, ErrCorrupt)
	p.releasePage(pg)
}

// TestSearchCorrupt_SearchLeafWithOverflow_LeafFullKeyError covers L597-599:
// Overflow cell where key overflows, prefix matches, leafFullKey returns error.
func TestSearchCorrupt_SearchLeafWithOverflow_LeafFullKeyError(t *testing.T) {
	p := tempPager(t)
	pg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: pg.pgno, writable: true}
	usableSize := bt.usablePageSize()
	maxLocal := maxLocalPayload(usableSize)

	// Key > maxLocal forces key overflow.
	bigKey := bytes.Repeat([]byte("k"), maxLocal+100)
	val := []byte("v")

	err = bt.rebuildLeafPage(pg, []cellData{{key: bigKey, value: val}})
	require.NoError(t, err)

	// Now craft the cell near page end so that searchLeafWithOverflow reads
	// the varints and prefix OK, but leafFullKey fails because
	// pos+nLocal+4 > dataLen (L831 in leafFullKey).
	// nLocal = localPayloadSize(totalPayload, usableSize).
	totalPayload := len(bigKey) + len(val)
	nLocal := localPayloadSize(totalPayload, usableSize)
	localKeyBytes := min(nLocal, len(bigKey))

	// varints: varint(bigKeyLen) = 2 bytes, varint(1) = 1 byte. payloadStart = newOff+3.
	// leafFullKey needs pos+nLocal+4 <= dataLen.
