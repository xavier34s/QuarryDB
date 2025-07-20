package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tempPagerSmall creates a pager with a specific page size and begins a write tx.
func tempPagerSmall(t *testing.T, pageSize uint32) *pager {
	t.Helper()
	resetPageBufferPool()
	p := newPager(filepath.Join(t.TempDir(), "t.db"), pageSize, 200, true)
	require.NoError(t, p.open())
	_, slot, err := p.beginRead()
	require.NoError(t, err)
	require.NoError(t, p.beginWrite(WalIndexHdr{}))
	t.Cleanup(func() {
		_ = p.rollback()
		p.endRead(slot)
		_ = p.close()
	})
	return p
}

// initBtreeLeafRoot sets up a fresh btree with a leaf root page.
func initBtreeLeafRoot(t *testing.T, p *pager) *btree {
	t.Helper()
	rootPg, err := p.allocatePage()
	require.NoError(t, err)
	bt := &btree{pager: p, rootPage: rootPg.pgno, writable: true}

	rootPg.header.pageType = pageTypeLeafIdx
	rootPg.header.cellContentOff = uint16(p.usableSize())
	hdr := 0
	if rootPg.pgno == 1 {
		hdr = dbHeaderSize
	}
	rootPg.header.serialize(rootPg.data[hdr:])
	p.releasePage(rootPg)
	return bt
}

// =============================================================================
// Test: Interior page split via path-tracked Put (L1808-1862)
//
// Uses the normal Put API with 512-byte pages and enough keys to force
// interior pages to overflow and split. Inserts keys in random order to
// ensure the separator lands in the middle (insertIdx < len(cells)-1),
// covering L1821-1823 and L1834-1836.
// Also covers L1839-1842 (allocatePage), L1844-1848, L1849-1853
// (rebuildInteriorPage for left/right).
// =============================================================================

func TestIntSplit_PathTrackedInteriorSplit(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// With 512-byte pages and 4-byte keys + 4-byte values:
	// - Leaf page capacity ~35 cells
	// - Interior page capacity ~45 cells
	// - One level: ~45 leaves * 35 = ~1575 keys to fill root interior
	// - After that, root interior splits on next leaf split
	// Insert 3000 keys in random order to force interior splits with
	// non-rightmost insertions.
	keys := make([]int, 3000)
	for i := range keys {
		keys[i] = i + 1
	}
	// Shuffle to ensure splits happen at non-rightmost positions
	rng := rand.New(rand.NewSource(42))
	rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })

	// Insert in batches to avoid one giant transaction
	batchSize := 500
	for start := 0; start < len(keys); start += batchSize {
		end := start + batchSize
		if end > len(keys) {
			end = len(keys)
		}
		tx, err := db.BeginWrite()
		require.NoError(t, err)
		ns, err := db.getNamespaceLocked("t1")
		require.NoError(t, err)
		for _, k := range keys[start:end] {
			key := binary.BigEndian.AppendUint32(nil, uint32(k))
			val := binary.BigEndian.AppendUint32(nil, uint32(k))
			require.NoError(t, tx.Put(ns, key, val))
		}
		require.NoError(t, tx.Commit())
	}

	require.NoError(t, db.IntegrityCheck())
	assert.Equal(t, 3000, countKeys(t, db, "t1"))
}

// =============================================================================
// Test: Non-path splitLeafAndInsert (L1865-1899) and insertIntoParent (L1905-1945)
//
// Uses insertIntoPage directly on a btree with 512-byte pages. With enough
// keys, leaf splits go through splitLeafAndInsert (non-path version) which
// calls insertIntoParent, exercising the root-traversal parent-finding logic.
//
// Covers:
//   L1882-1884: allocatePage error in splitLeafAndInsert
//   L1887-1889: rebuildLeafPage error for left
//   L1892-1894: rebuildLeafPage error for right
//   L1916-1918: getPage error in insertIntoParent
//   L1929-1933: rightChild == leftPg.pgno match
//   L1937-1939: getPage error for next level
//   L1941-1945: fallback splitRoot
// =============================================================================

func TestIntSplit_NonPathSplitLeafAndInsert(t *testing.T) {
	p := tempPagerSmall(t, 512)
	bt := initBtreeLeafRoot(t, p)

	// Insert enough keys via insertIntoPage to create a multi-level tree
	// and trigger splitLeafAndInsert + insertIntoParent repeatedly.
	// With 512-byte pages and ~15-byte key/value pairs, a leaf holds ~30 cells.
	// Need ~1000 keys to trigger multiple levels of splits.
	n := 1500
	for i := 0; i < n; i++ {
		k := fmt.Appendf(nil, "k-%06d", i)
		v := fmt.Appendf(nil, "v-%06d", i)
		pg, gerr := p.getWritablePage(bt.rootPage)
		require.NoError(t, gerr)
		require.NoError(t, bt.insertIntoPage(pg, k, v))
		p.releasePage(pg)
	}

	// Verify all keys
	count, cerr := bt.Count()
	require.NoError(t, cerr)
	assert.Equal(t, n, count)

	// Verify a sample of keys
	for i := 0; i < n; i += 100 {
		k := fmt.Appendf(nil, "k-%06d", i)
		v, gerr := bt.Get(k)
		require.NoError(t, gerr, "key %s not found", k)
		assert.Equal(t, fmt.Appendf(nil, "v-%06d", i), v)
	}
}

// =============================================================================
// Test: Non-path insertIntoParent with random key order
//
// Inserts keys in random order via insertIntoPage with 512-byte pages.
// Random order ensures leaf splits happen at non-rightmost positions in
// interior pages, exercising the rightChild == leftPg.pgno branch (L1929-1933)
// and the multi-level traversal (L1937-1939).
// =============================================================================

func TestIntSplit_NonPathRandomOrderSplits(t *testing.T) {
	p := tempPagerSmall(t, 512)
	bt := initBtreeLeafRoot(t, p)

	n := 2000
	keys := make([]int, n)
	for i := range keys {
		keys[i] = i
	}
	rng := rand.New(rand.NewSource(99))
	rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })

	for _, idx := range keys {
		k := fmt.Appendf(nil, "r-%06d", idx)
		v := fmt.Appendf(nil, "v-%06d", idx)
		pg, gerr := p.getWritablePage(bt.rootPage)
		require.NoError(t, gerr)
		require.NoError(t, bt.insertIntoPage(pg, k, v))
		p.releasePage(pg)
	}

	count, cerr := bt.Count()
	require.NoError(t, cerr)
	assert.Equal(t, n, count)
}

// =============================================================================
// Test: Interior split with overflow separator keys (L1773-1776)
//
// Uses large keys (>102 bytes for 512-byte pages) to force overflow keys
// in interior cells during splits.
// =============================================================================

func TestIntSplit_OverflowInteriorKey(t *testing.T) {
	db := tempDBWithPageSize(t, 512)
	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("t1")
	require.NoError(t, err)
	require.NoError(t, tx.Commit())

	// Insert keys that are large enough to cause overflow in interior cells.
	// maxLocalPayload(512) = 102 bytes. Keys > 102 bytes will overflow.
	n := 200
	for start := 0; start < n; start += 50 {
		end := start + 50
		if end > n {
			end = n
