package btree

// B-tree implementation modeled after SQLite's btree.c.
// Uses index-style B-tree where both keys and values are stored as byte slices.
// Keys are sorted in byte order. Each cell stores: key-length | key | value-length | value.

import (
	"bytes"
	"encoding/binary"
	"slices"
	"sync/atomic"
)

// debugOverflowReadErrors is a test-only toggle retained as a stricter-debug
// aid. collectLeafCells and collectInteriorCells now propagate overflow
// read/parse errors directly (instead of silently ignoring them), so this flag
// no longer gates a panic in the collectors; real error propagation supersedes
// it. Set via atomic for test use only.
var debugOverflowReadErrors atomic.Int32

// SetDebugOverflowReadErrors enables or disables the test-only debug toggle.
// The collectors now surface overflow read errors directly, so this is a no-op
// for production behavior; kept for test compatibility.
func SetDebugOverflowReadErrors(enabled bool) {
	if enabled {
		debugOverflowReadErrors.Store(1)
	} else {
		debugOverflowReadErrors.Store(0)
	}
}

// Events reported by searchLeafOverflowProbe (test-only).
const (
	// searchProbePrefixShortCircuit is reported when the on-page local key
	// prefix alone decides the ordering for an overflow cell, so the full
	// overflow key is NOT read (the intended optimization win).
	searchProbePrefixShortCircuit = iota
	// searchProbeFullKeyRead is reported when the prefix compares equal on
	// cmpLen and the search therefore falls through to a full leafFullKey
	// read instead of making a truncated decision.
	searchProbeFullKeyRead
)

// searchLeafOverflowProbe is a test-only hook for searchLeafWithOverflow's
// overflow-key prefix shortcut. It is nil in production (the only cost is a
// nil-check, and only on the overflow-key branch). Tests set it to pin the
// by-design invariant documented at
// docs/btree/NOTES.md#old-drift-binsearch-rawbytes-prefix-no-overflow-cache:
// a truncated prefix decision (prefixCmp != 0) may short-circuit, but whenever
// the prefix compares EQUAL on cmpLen the code MUST fall through to a full key
// read so no decision is made on truncated bytes.
var searchLeafOverflowProbe func(event int)

// pathEntry records one level of the root-to-leaf descent performed by
// Put/Delete/insertIntoParent. It mirrors SQLite's cursor stack pair
// (apPage[i], aiIdx[i]) at btreeInt.h:553-556.
//
//	pgno    — page number of the interior node at this level.
//	cellIdx — index within that page that we descended through:
//	            0..nCell-1  -> the i-th cell's leftChild was followed;
//	            == nCell    -> descended via the page's rightChild.
//	          This is exactly searchInterior's second return value
//	          (see below).
//	nCell   — pg.header.cellCount at descent time. Carried so that the
//	          rightmost-child check (cellIdx == nCell) is O(1) without
//	          re-reading the parent. Required by the balance_quick
//	          dispatch guard in splitLeafAndInsertWithPath.
//
// Invariant: each cellIdx is consumed at most once, during upward
// propagation at its own level. After a divider is inserted into
// `pgno`, the cellIdx for `pgno` is never consulted again; higher-level
// cellIdx values remain valid because a lower split changes a parent's
// *contents* but not which pgno the grandparent points to.
type pathEntry struct {
	pgno    uint32
	cellIdx uint16
	nCell   uint16
}

// btree represents a single B-tree (one namespace).
type btree struct {
	pager       *pager
	cache       *pcache // per-reader private page cache (nil for writers)
	rootPage    uint32
	walMaxFrame uint32 // WAL snapshot for this operation (0 = use pager default)
	writable    bool   // true if this btree is used by a write transaction
}

// getPage returns a page using this btree's walMaxFrame for snapshot isolation.
func (bt *btree) getPage(pgno uint32) (*page, error) {
	if bt.writable {
		// Use pager.getPage which uses wal.nFrame (not the frozen
		// bt.walMaxFrame) so the writer sees its own spilled pages.
		return bt.pager.getPage(pgno)
	}
	// Reader: use private cache for snapshot isolation. Falls back to
	// uncached reads when bt.cache is nil.
	return bt.pager.getPageReader(pgno, bt.walMaxFrame, bt.cache)
}

// descendChild fetches a child page reached from an interior cell during
// cursor descent, after rejecting an out-of-range pgno as corruption.
// ~ C's getAndInitPage upfront guard `if( pgno>btreePagecount(pBt) ) return
// SQLITE_CORRUPT_BKPT` (btree.c:2396-2399), the getter used for every
// interior->child step in moveToChild / the inlined seek (btree.c:5475,6252).
// The pager getters keep zero-filling above-bound pages (drift-4); this guard
// lives at the descent call site so a wild or freed child pointer fails fast
// with ErrCorrupt instead of descending into a fabricated zero page. The bound
// is the snapshot page count: the writer's live p.dbSize (cache==nil) or the
// reader cache's frozen snapshot bound, exactly as readerDbSizeBound resolves.
//
// It additionally rejects a descended INTERIOR child with cellCount<1, mirroring
// moveToChild's `pPage->nCell<1 -> SQLITE_CORRUPT_PGNO` guard (btree.c:5477-5482,
// inlined at btree.c:6253-6258). On a valid quarrydb tree this is unreachable —
// the delete-rebalance cascade (completeMergeUpward) never persists a zero-cell
// non-root interior, and the one legal 0-cell interior is page 1 as root (the
// skipped balance-shallower collapse), which callers route via rightChild before
// descending — so this is pure corruption-hardening (see the drift-11 invariant
// test, docs/btree/NOTES.md#drift-11-movetochild-child-page-ncell-greater-than-equal-one-descent-).
// Without it, searchInterior on a corrupt n==0 interior would dereference the
// cleared first cell-pointer slot as a bogus child pgno instead of routing to
// rightChild; failing fast here yields ErrCorrupt instead of a wild descent.
func (bt *btree) descendChild(childPgno uint32) (*page, error) {
	if childPgno == 0 || childPgno > bt.pager.readerDbSizeBound(bt.cache) {
		return nil, ErrCorrupt
	}
	pg, err := bt.getPage(childPgno)
	if err != nil {
		return nil, err
	}
	if pg.header.isInterior() && pg.header.cellCount < 1 {
		bt.pager.releasePage(pg)
		return nil, ErrCorrupt
	}
	return pg, nil
}

// usablePageSize returns the usable page size, accounting for reserved space.
func (bt *btree) usablePageSize() int {
	return bt.pager.usableSize()
}

// cellData represents a parsed cell from a B-tree page.
type cellData struct {
	key        []byte
	value      []byte
	leftChild  uint32 // only for interior pages
	overflowPg uint32 // overflow page number (0 = no overflow)
	rawCell    []byte // raw on-page cell bytes for passthrough during splits
}

// parseLeafCell parses a leaf cell at the given offset in page data.
// Leaf cell format (v5): [varint(keyLen)] [varint(valLen)] [key||value] [4-byte overflow?]
// When usableSize is 0 (via this wrapper), overflow detection is skipped.
func parseLeafCell(data []byte, offset int) (cellData, int, error) {
	return parseLeafCellWithSize(data, offset, 0)
}

// parseLeafCellWithSize is like parseLeafCell but uses usableSize to detect overflow.
// If usableSize is 0, overflow detection is skipped.
//
// IMPORTANT: For overflow cells, c.key and c.value are the LOCAL portions only.
// c.key may be a prefix (not the full key). Callers needing the full key must
// check c.overflowPg != 0 and use leafFullKey.
// DRIFT: leaf cell-size computation omits SQLite's `if nSize<4 nSize=4` clamp See docs/btree/NOTES.md#drift-26-leaf-cell-size-missing-four-byte-minimum-clamp
func parseLeafCellWithSize(data []byte, offset int, usableSize int) (cellData, int, error) {
	var c cellData
	pos := offset
	dataLen := len(data)

	if pos >= dataLen {
		return c, 0, ErrCorrupt
	}

	// Read keyLen varint
	keyLen, n, err := getVarintSafe(data[pos:])
	if err != nil {
		return c, 0, ErrCorrupt
	}
	pos += n

	if pos >= dataLen {
		return c, 0, ErrCorrupt
	}

	// Read valLen varint (immediately after keyLen in new format)
	valLen, n, err := getVarintSafe(data[pos:])
	if err != nil {
		return c, 0, ErrCorrupt
	}
	pos += n

	if int(keyLen) < 0 || int(keyLen) > maxPayloadAlloc || int(valLen) < 0 || int(valLen) > maxPayloadAlloc {
		return c, 0, ErrCorrupt
	}
	totalPayload := int(keyLen) + int(valLen)
	if totalPayload < 0 || totalPayload > maxPayloadAlloc {
		return c, 0, ErrCorrupt
	}
	maxLocal := 0
	if usableSize > 0 {
		maxLocal = maxLocalPayload(usableSize)
	}

	if usableSize > 0 && totalPayload > maxLocal {
		// Overflow cell: payload is (key||value) contiguous blob,
		// only nLocal bytes stored on-page.
		nLocal := localPayloadSize(totalPayload, usableSize)
		if pos+nLocal+4 > dataLen {
			return c, 0, ErrCorrupt
		}
		// Distribute local bytes between key and value
		localKeyBytes := min(nLocal, int(keyLen))
		localValBytes := nLocal - localKeyBytes
		c.key = data[pos : pos+localKeyBytes]
		pos += localKeyBytes
		if localValBytes > 0 {
			c.value = data[pos : pos+localValBytes]
			pos += localValBytes
		}
		c.overflowPg = binary.BigEndian.Uint32(data[pos : pos+4])
		pos += 4
	} else {
		if int(keyLen) < 0 || pos+int(keyLen) > dataLen {
			return c, 0, ErrCorrupt
		}
		c.key = data[pos : pos+int(keyLen)]
		pos += int(keyLen)
		if int(valLen) < 0 || pos+int(valLen) > dataLen {
			return c, 0, ErrCorrupt
		}
		c.value = data[pos : pos+int(valLen)]
		pos += int(valLen)
	}

	return c, pos - offset, nil
}

// parseInteriorCell parses an interior cell at the given offset.
// Interior cell format: 4-byte left child | varint(keyLen) | key_local | [4-byte overflow pgno]
// When keyLen exceeds maxLocal, only localPayloadSize bytes of key are stored
// in-page and the rest is on overflow pages (matching SQLite's index btree interior cells).
// If usableSize is 0, overflow detection is skipped.
// keyLen is validated against maxPayloadAlloc (mirroring parseLeafCellWithSize and
// C's btreeParseCellPtrIndex u32 nPayload truncation) to reject oversized/negative lengths.
func parseInteriorCell(data []byte, offset int, usableSize ...int) (cellData, int, error) {
	var c cellData
	pos := offset
	dataLen := len(data)

	if pos+4 > dataLen {
		return c, 0, ErrCorrupt
	}
	c.leftChild = binary.BigEndian.Uint32(data[pos : pos+4])
	pos += 4

	if pos >= dataLen {
		return c, 0, ErrCorrupt
	}
	keyLen, n, err := getVarintSafe(data[pos:])
	if err != nil {
		return c, 0, ErrCorrupt
	}
	pos += n

	if int(keyLen) < 0 || int(keyLen) > maxPayloadAlloc {
		return c, 0, ErrCorrupt
	}

	us := 0
	if len(usableSize) > 0 {
		us = usableSize[0]
	}

	if us > 0 && int(keyLen) > maxLocalPayload(us) {
		localSize := localPayloadSize(int(keyLen), us)
		if pos+localSize+4 > dataLen {
			return c, 0, ErrCorrupt
		}
		c.key = data[pos : pos+localSize]
		pos += localSize
		c.overflowPg = binary.BigEndian.Uint32(data[pos : pos+4])
		pos += 4
	} else {
		if int(keyLen) < 0 || pos+int(keyLen) > dataLen {
			return c, 0, ErrCorrupt
		}
		c.key = data[pos : pos+int(keyLen)]
		pos += int(keyLen)
	}

	return c, pos - offset, nil
}

// leafCellSize returns the serialized size of a leaf cell (no overflow).
// Format: [varint(keyLen)] [varint(valLen)] [key] [value]
// DRIFT: leaf cell-size computation omits SQLite's `if nSize<4 nSize=4` clamp See docs/btree/NOTES.md#drift-26-leaf-cell-size-missing-four-byte-minimum-clamp
func leafCellSize(key, value []byte) int {
	return varintSize(uint64(len(key))) + varintSize(uint64(len(value))) + len(key) + len(value)
}

// leafSplitPoint finds the optimal split index for leaf cells, targeting ~2/3 fill
// on the left page (SQLite-style). Returns the index of the first cell that should
// go to the right page. The returned value is always in [1, len(cells)-1], so
// both left and right sides have at least one cell.
//
// SQLite's balance_nonroot (btree.c ~line 8600) redistributes cells among siblings
// so that each page is approximately equally full. For a simple 2-way split, this
// translates to keeping the left page as full as possible (up to ~2/3 of usable
// space) so that future insertions into either side are less likely to trigger
// another split.
func leafSplitPoint(cells []cellData, usableSize int) int {
	if len(cells) <= 2 {
		return 1
	}

	// Target: fill the left page to ~2/3 of usable space.
	// Available space = usableSize - leafHeaderSize (8 bytes).
	// Each cell also needs a 2-byte cell pointer.
	target := (usableSize - 8) * 2 / 3
	cumSize := 0
	bestIdx := len(cells) / 2 // fallback to 50/50

	for i, c := range cells {
		var cellSz int
		if c.rawCell != nil {
			cellSz = len(c.rawCell) + 2 // +2 for cell pointer
		} else {
			cellSz = leafCellSizeWithOverflow(c.key, c.value, usableSize) + 2
		}
		if i == 0 {
			// always put at least 1 cell on left
			cumSize += cellSz
			continue
		}
		if cumSize+cellSz > target {
			bestIdx = i
			break
		}
		cumSize += cellSz
		if i == len(cells)-1 {
			// Don't put all cells on the left; right needs at least 1
			bestIdx = i
		}
	}

	// Ensure at least 1 cell on each side
	if bestIdx < 1 {
		bestIdx = 1
	}
	if bestIdx >= len(cells) {
		bestIdx = len(cells) - 1
	}
	return bestIdx
}

// interiorSplitPoint finds the optimal split index for interior cells, targeting
// ~2/3 fill on the left page. Returns the index of the middle cell that will be
// promoted as the separator. The left page gets cells[:mid], the right page
// gets cells[mid+1:], and cells[mid] is promoted to the parent.
// The returned value is always in [1, len(cells)-2] when len(cells) >= 3,
// or len(cells)/2 for smaller arrays.
func interiorSplitPoint(cells []cellData, usableSize int) int {
	if len(cells) <= 2 {
		return len(cells) / 2
	}

	// Target: fill the left page to ~2/3 of usable space.
	// Available space = usableSize - interiorHeaderSize (12 bytes).
	// Each cell also needs a 2-byte cell pointer.
	target := (usableSize - 12) * 2 / 3
	cumSize := 0
	bestIdx := len(cells) / 2 // fallback to 50/50

	for i, c := range cells {
		cellSz := interiorCellSizeWithOverflow(c.key, usableSize) + 2
		if i > 0 && cumSize+cellSz > target {
			bestIdx = i
			break
		}
		cumSize += cellSz
		if i == len(cells)-1 {
			bestIdx = i
		}
	}

	// For interior splits, the cell at bestIdx is promoted.
	// Ensure at least 1 cell on left (bestIdx >= 1) and
	// at least 1 cell on right (bestIdx <= len(cells)-2).
	if bestIdx < 1 {
		bestIdx = 1
	}
	if bestIdx > len(cells)-2 {
		bestIdx = len(cells) - 2
	}
	return bestIdx
}

// leafCellSizeWithOverflow returns the in-page size of a leaf cell, accounting for overflow.
// The payload (key||value) is treated as a single blob for overflow purposes.
// DRIFT: leaf cell-size computation omits SQLite's `if nSize<4 nSize=4` clamp See docs/btree/NOTES.md#drift-26-leaf-cell-size-missing-four-byte-minimum-clamp
func leafCellSizeWithOverflow(key, value []byte, usableSize int) int {
	totalPayload := len(key) + len(value)
	hdr := varintSize(uint64(len(key))) + varintSize(uint64(len(value)))
	maxLocal := maxLocalPayload(usableSize)
	if totalPayload > maxLocal {
		nLocal := localPayloadSize(totalPayload, usableSize)
		return hdr + nLocal + overflowPtrSize
	}
	return hdr + totalPayload
}

// leafCellSizeFromLengths returns the in-page size of a leaf cell from key/value lengths.
// Same as leafCellSizeWithOverflow but takes int lengths instead of byte slices.
// DRIFT: leaf cell-size computation omits SQLite's `if nSize<4 nSize=4` clamp See docs/btree/NOTES.md#drift-26-leaf-cell-size-missing-four-byte-minimum-clamp
func leafCellSizeFromLengths(keyLen, valLen, usableSize int) int {
	totalPayload := keyLen + valLen
	hdr := varintSize(uint64(keyLen)) + varintSize(uint64(valLen))
	maxLocal := maxLocalPayload(usableSize)
	if totalPayload > maxLocal {
		nLocal := localPayloadSize(totalPayload, usableSize)
		return hdr + nLocal + overflowPtrSize
	}
	return hdr + totalPayload
}

// interiorCellSize returns the serialized size of an interior cell (no overflow).
func interiorCellSize(key []byte) int {
	return 4 + varintSize(uint64(len(key))) + len(key)
}

// interiorCellSizeWithOverflow returns the in-page size of an interior cell,
// accounting for overflow. Matches SQLite's cellSizePtr() for index btrees.
func interiorCellSizeWithOverflow(key []byte, usableSize int) int {
	keyLen := len(key)
	maxLocal := maxLocalPayload(usableSize)
	if keyLen > maxLocal {
		localSize := localPayloadSize(keyLen, usableSize)
		return 4 + varintSize(uint64(keyLen)) + localSize + overflowPtrSize
	}
	return interiorCellSize(key)
}

// writeLeafCell writes a leaf cell to buf and returns bytes written.
// DRIFT: Leaf cell uses 2 varints (keyLen,valLen) vs SQLite's 1 varint(nPayload) for key/value sema See docs/btree/NOTES.md#old-drift-leaf-cell-two-varint-keyvalue-format
func writeLeafCell(buf []byte, key, value []byte) int {
	pos := 0
	pos += putVarint(buf[pos:], uint64(len(key)))
	pos += putVarint(buf[pos:], uint64(len(value)))
	copy(buf[pos:], key)
	pos += len(key)
	copy(buf[pos:], value)
	pos += len(value)
	return pos
}

// writeLeafCellOverflow writes a leaf cell with overflow.
// nLocal is the number of bytes of (key||value) stored on-page.
// DRIFT: Leaf cell uses 2 varints (keyLen,valLen) vs SQLite's 1 varint(nPayload) for key/value sema See docs/btree/NOTES.md#old-drift-leaf-cell-two-varint-keyvalue-format
func writeLeafCellOverflow(buf []byte, key []byte, value []byte, nLocal int, overflowPgno uint32) int {
	pos := 0
	pos += putVarint(buf[pos:], uint64(len(key)))
	pos += putVarint(buf[pos:], uint64(len(value)))
	// Write first nLocal bytes of (key || value)
	localKeyBytes := min(nLocal, len(key))
	copy(buf[pos:], key[:localKeyBytes])
	pos += localKeyBytes
	localValBytes := nLocal - localKeyBytes
	if localValBytes > 0 {
		copy(buf[pos:], value[:localValBytes])
		pos += localValBytes
	}
	binary.BigEndian.PutUint32(buf[pos:], overflowPgno)
	pos += 4
	return pos
}

// writeInteriorCell writes an interior cell to buf and returns bytes written.
func writeInteriorCell(buf []byte, leftChild uint32, key []byte) int {
	binary.BigEndian.PutUint32(buf[0:4], leftChild)
	pos := 4
	pos += putVarint(buf[pos:], uint64(len(key)))
	copy(buf[pos:], key)
	pos += len(key)
	return pos
}

// writeInteriorCellOverflow writes an interior cell with overflow pointer.
// localKey is the portion of key stored in-page, fullKeyLen is the total key length.
func writeInteriorCellOverflow(buf []byte, leftChild uint32, fullKeyLen int, localKey []byte, overflowPgno uint32) int {
	binary.BigEndian.PutUint32(buf[0:4], leftChild)
	pos := 4
	pos += putVarint(buf[pos:], uint64(fullKeyLen))
	copy(buf[pos:], localKey)
	pos += len(localKey)
	binary.BigEndian.PutUint32(buf[pos:], overflowPgno)
	pos += 4
	return pos
}

// searchLeafPage does binary search on a leaf page, returns the cell index
// where key should be inserted. If found, returns (index, true, nil).
// Returns ErrCorrupt if the page data is malformed.
//
// This function does NOT support overflow keys (it reads the local key prefix).
// For pages that may have overflow keys, use bt.searchLeaf or
// searchLeafWithOverflow instead. For non-overflow cells (the common case),
// this is the fastest path.
// DRIFT: searchLeafPage lacks indexCellCompare's overflow-cell classification guard See docs/btree/NOTES.md#drift-28-searchleafpage-missing-overflow-cell-compare-guard
func searchLeafPage(pg *page, key []byte) (int, bool, error) {
	n := int(pg.header.cellCount)
	data := pg.data
	dataLen := len(data)
	cpOff := pg.cellPointerOffset()
	lo, hi := 0, n
	for lo < hi {
		mid := lo + (hi-lo)/2
		cpBase := cpOff + mid*2
		if cpBase+2 > dataLen {
			return 0, false, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		if off >= dataLen {
			return 0, false, ErrCorrupt
		}
		// New format: [varint(keyLen)] [varint(valLen)] [key||value...]
		// Fast path: 1-byte keyLen varint (< 128)
		var cellKey []byte
		b := data[off]
		if b < 0x80 {
			kl := int(b)
			// Skip valLen varint (1-byte fast path)
			valOff := off + 1
			if valOff >= dataLen {
				return 0, false, ErrCorrupt
			}
			if data[valOff] < 0x80 {
				// Both varints are 1-byte — common fast path
				keyStart := valOff + 1
				end := keyStart + kl
				if end > dataLen {
					return 0, false, ErrCorrupt
				}
				cellKey = data[keyStart:end]
			} else {
				// Multi-byte valLen varint
				_, vn, verr := getVarintSafe(data[valOff:])
				if verr != nil {
					return 0, false, ErrCorrupt
				}
				keyStart := valOff + vn
				end := keyStart + kl
				if end > dataLen {
					return 0, false, ErrCorrupt
				}
				cellKey = data[keyStart:end]
			}
		} else {
			keyLen, kn, err := getVarintSafe(data[off:])
			if err != nil {
				return 0, false, ErrCorrupt
			}
			pos := off + kn
			if pos >= dataLen {
				return 0, false, ErrCorrupt
			}
			_, vn, verr := getVarintSafe(data[pos:])
			if verr != nil {
				return 0, false, ErrCorrupt
			}
			keyStart := pos + vn
			end := keyStart + int(keyLen)
			if int(keyLen) < 0 || end > dataLen {
				return 0, false, ErrCorrupt
			}
			cellKey = data[keyStart:end]
		}
		cmp := bytes.Compare(cellKey, key)
		if cmp == 0 {
			return mid, true, nil
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo, false, nil
}

// searchLeaf does binary search on a leaf page with overflow key support.
// Used by btree methods that need to search leaves where keys may overflow.
func (bt *btree) searchLeaf(pg *page, key []byte) (int, bool, error) {
	usableSize := bt.usablePageSize()
	return searchLeafWithOverflow(pg, key, usableSize, bt.pager, bt.walMaxFrame, bt.cache)
}

// searchLeafWithOverflow is a standalone function for searching leaf pages
// with overflow key support. Used by ReadTx which doesn't have a btree struct.
// DRIFT: Search uses raw bytes.Compare + prefix-before-overflow-read and has no aOverflow page cach See docs/btree/NOTES.md#old-drift-binsearch-rawbytes-prefix-no-overflow-cache
func searchLeafWithOverflow(pg *page, key []byte, usableSize int, p *pager, walMaxFrame uint32, cache *pcache) (int, bool, error) {
	n := int(pg.header.cellCount)
	data := pg.data
	dataLen := len(data)
	cpOff := pg.cellPointerOffset()
	maxLocal := maxLocalPayload(usableSize)
	lo, hi := 0, n
	for lo < hi {
		mid := lo + (hi-lo)/2
		cpBase := cpOff + mid*2
		if cpBase+2 > dataLen {
			return 0, false, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		if off >= dataLen {
			return 0, false, ErrCorrupt
		}

		// Read keyLen and valLen varints
		keyLen, kn, kerr := getVarintSafe(data[off:])
		if kerr != nil {
			return 0, false, ErrCorrupt
		}
		pos := off + kn
		if pos >= dataLen {
			return 0, false, ErrCorrupt
		}
		valLen, vn, verr := getVarintSafe(data[pos:])
		if verr != nil {
			return 0, false, ErrCorrupt
		}
		payloadStart := pos + vn

		totalPayload := int(keyLen) + int(valLen)
		var cellKey []byte
		if totalPayload <= maxLocal {
			// Fast path: no overflow, key fully on-page
			end := payloadStart + int(keyLen)
			if int(keyLen) < 0 || end > dataLen {
				return 0, false, ErrCorrupt
			}
			cellKey = data[payloadStart:end]
		} else {
			// Overflow cell — may need to read full key
			nLocal := localPayloadSize(totalPayload, usableSize)
			localKeyBytes := min(nLocal, int(keyLen))
			if localKeyBytes == int(keyLen) {
				// Key fits fully in local portion
				end := payloadStart + localKeyBytes
				if end > dataLen {
					return 0, false, ErrCorrupt
				}
				cellKey = data[payloadStart:end]
			} else {
				// Key overflows — compare prefix first for early exit
				if payloadStart+localKeyBytes > dataLen {
					return 0, false, ErrCorrupt
				}
				prefix := data[payloadStart : payloadStart+localKeyBytes]
				cmpLen := min(localKeyBytes, len(key))
				prefixCmp := bytes.Compare(prefix[:cmpLen], key[:cmpLen])
				if prefixCmp != 0 {
					// Prefix alone determines ordering
					if searchLeafOverflowProbe != nil {
						searchLeafOverflowProbe(searchProbePrefixShortCircuit)
					}
					if prefixCmp < 0 {
						lo = mid + 1
					} else {
						hi = mid
					}
					continue
				}
				// Need full key — read from overflow
				if searchLeafOverflowProbe != nil {
					searchLeafOverflowProbe(searchProbeFullKeyRead)
				}
				var fkerr error
				cellKey, fkerr = leafFullKey(data, off, usableSize, p, walMaxFrame, cache)
				if fkerr != nil {
					return 0, false, fkerr
				}
			}
		}

		cmp := bytes.Compare(cellKey, key)
		if cmp == 0 {
			return mid, true, nil
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo, false, nil
}

// interiorCellKey extracts the key from an interior cell at the given offset
// without allocating a cellData struct. Returns the key slice (pointing into
// the page buffer for non-overflow keys) and the left child page number.
// For keys that fit locally, the returned slice points into the page buffer.
// For overflow keys, this function cannot read the full key — use
// interiorCellFullKey instead.
func interiorCellKey(data []byte, offset int) (key []byte, leftChild uint32, err error) {
	dataLen := len(data)
	if offset+5 > dataLen {
		return nil, 0, ErrCorrupt
	}
	leftChild = binary.BigEndian.Uint32(data[offset : offset+4])
	// Fast path: 1-byte varint for key lengths < 128 (common case)
	b := data[offset+4]
	if b < 0x80 {
		keyStart := offset + 5
		keyEnd := keyStart + int(b)
		if keyEnd > dataLen {
			return nil, 0, ErrCorrupt
		}
		return data[keyStart:keyEnd], leftChild, nil
	}
	keyLen, n, verr := getVarintSafe(data[offset+4:])
	if verr != nil {
		return nil, 0, ErrCorrupt
	}
	keyStart := offset + 4 + n
	keyEnd := keyStart + int(keyLen)
	if int(keyLen) < 0 || keyEnd > dataLen {
		return nil, 0, ErrCorrupt
	}
	return data[keyStart:keyEnd], leftChild, nil
}

// interiorCellFullKey extracts the full key from an interior cell, reading
// overflow pages if necessary. Returns an allocated copy for overflow keys.
func (bt *btree) interiorCellFullKey(data []byte, offset int, usableSize int) (key []byte, leftChild uint32, err error) {
	dataLen := len(data)
	if offset+4 > dataLen {
		return nil, 0, ErrCorrupt
	}
	leftChild = binary.BigEndian.Uint32(data[offset : offset+4])
	key, err = interiorFullKey(data, offset, usableSize, bt.pager, bt.walMaxFrame, bt.cache)
	return key, leftChild, err
}

// searchInteriorPage is a package-level wrapper for backward compatibility
// with tests. It does not support overflow keys. Use bt.searchInterior instead.
func searchInteriorPage(pg *page, key []byte) (childPgno uint32, cellIdx int, err error) {
	n := int(pg.header.cellCount)
	// 0-cell interior: the whole tree lives under rightChild. Legal only on
	// page 1, where collapseSingleChild may skip the balance-shallower collapse
	// (child too full to absorb the 100-byte header offset); anywhere else it is
	// corruption. Mirrors moveToRoot (btree.c:5606-5613): `if( pRoot->pgno!=1 )
	// return SQLITE_CORRUPT_BKPT` then descend into rightChild.
	if n == 0 {
		if pg.pgno != 1 {
			return 0, 0, ErrCorrupt
		}
		return pg.header.rightChild, 0, nil
	}
	data := pg.data
	dataLen := len(data)
	cpOff := pg.cellPointerOffset()
	lo, hi := 0, n
	for lo < hi {
		mid := lo + (hi-lo)/2
		cpBase := cpOff + mid*2
		if cpBase+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		cellKey, _, kerr := interiorCellKey(data, off)
		if kerr != nil {
			return 0, 0, kerr
		}
		cmp := bytes.Compare(cellKey, key)
		if cmp == 0 {
			lo = mid + 1
			break
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		if cpOff+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpOff:]))
		_, lc, kerr := interiorCellKey(data, off)
		if kerr != nil {
			return 0, 0, kerr
		}
		return lc, 0, nil
	}
	if lo < n {
		cpBase := cpOff + lo*2
		if cpBase+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		_, lc, kerr := interiorCellKey(data, off)
		if kerr != nil {
			return 0, 0, kerr
		}
		return lc, lo, nil
	}
	return pg.header.rightChild, n, nil
}

// searchInteriorWithOverflow is a standalone function for searching interior pages
// with overflow key support. Used by ReadTx which doesn't have a btree struct.
func searchInteriorWithOverflow(pg *page, key []byte, usableSize int, p *pager, walMaxFrame uint32, cache *pcache) (childPgno uint32, cellIdx int, err error) {
	n := int(pg.header.cellCount)
	// 0-cell interior: page 1 only, descend rightChild (see searchInteriorPage).
	if n == 0 {
		if pg.pgno != 1 {
			return 0, 0, ErrCorrupt
		}
		return pg.header.rightChild, 0, nil
	}
	data := pg.data
	dataLen := len(data)
	cpOff := pg.cellPointerOffset()
	lo, hi := 0, n
	for lo < hi {
		mid := lo + (hi-lo)/2
		cpBase := cpOff + mid*2
		if cpBase+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		cellKey, kerr := interiorFullKey(data, off, usableSize, p, walMaxFrame, cache)
		if kerr != nil {
			return 0, 0, kerr
		}
		cmp := bytes.Compare(cellKey, key)
		if cmp == 0 {
			lo = mid + 1
			break
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		if cpOff+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpOff:]))
		if off+4 > dataLen {
			return 0, 0, ErrCorrupt
		}
		lc := binary.BigEndian.Uint32(data[off : off+4])
		return lc, 0, nil
	}
	if lo < n {
		cpBase := cpOff + lo*2
		if cpBase+2 > dataLen {
			return 0, 0, ErrCorrupt
		}
		off := int(binary.BigEndian.Uint16(data[cpBase:]))
		if off+4 > dataLen {
			return 0, 0, ErrCorrupt
		}
		lc := binary.BigEndian.Uint32(data[off : off+4])
		return lc, lo, nil
	}
	return pg.header.rightChild, n, nil
}

// leafFullKey reads the full key from a leaf cell, reading overflow pages
// if the key spills. Returns a slice into page buffer for non-overflow keys,
// or an allocated copy for overflow keys.
// Matches SQLite's accessPayload() slow path in sqlite3BtreeIndexMoveto().
func leafFullKey(data []byte, offset int, usableSize int, p *pager, walMaxFrame uint32, cache *pcache) ([]byte, error) {
	dataLen := len(data)
	if offset >= dataLen {
		return nil, ErrCorrupt
	}
	keyLen, n, err := getVarintSafe(data[offset:])
	if err != nil {
		return nil, ErrCorrupt
	}
	pos := offset + n
	if pos >= dataLen {
		return nil, ErrCorrupt
	}
	valLen, n, err := getVarintSafe(data[pos:])
	if err != nil {
		return nil, ErrCorrupt
	}
	pos += n

	if int(keyLen) < 0 || int(keyLen) > maxPayloadAlloc {
		return nil, ErrCorrupt
	}
	if int(valLen) < 0 || int(valLen) > maxPayloadAlloc {
		return nil, ErrCorrupt
	}

	totalPayload := int(keyLen) + int(valLen)
	if totalPayload < 0 || totalPayload > maxPayloadAlloc {
		return nil, ErrCorrupt
	}
	maxLocal := maxLocalPayload(usableSize)

	if totalPayload <= maxLocal {
		// No overflow: key is fully on-page
		if pos+int(keyLen) > dataLen {
			return nil, ErrCorrupt
		}
		return data[pos : pos+int(keyLen)], nil
	}

	// Overflow cell
	nLocal := localPayloadSize(totalPayload, usableSize)
	localKeyBytes := min(nLocal, int(keyLen))

	if localKeyBytes == int(keyLen) {
		// Key fits fully in local portion (only value overflows)
		if pos+localKeyBytes > dataLen {
			return nil, ErrCorrupt
		}
		return data[pos : pos+localKeyBytes], nil
	}

	// Key overflows: allocate and reconstruct
	if pos+nLocal+4 > dataLen {
		return nil, ErrCorrupt
	}
	fullKey := make([]byte, int(keyLen))
	copy(fullKey, data[pos:pos+localKeyBytes])
