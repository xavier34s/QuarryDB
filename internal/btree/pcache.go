package btree

// pcache implements a page cache with LRU eviction, modeled after SQLite's
// pcache1.c. It maps page numbers to in-memory page objects and manages
// dirty page tracking, admission control, and buffer recycling through the
// global slab allocator (page_slab.go).
//
// Each pcache instance is owned by a single goroutine (writer or reader),
// so no mutex is needed. This matches SQLite's per-connection page cache model.
//
// Drifts from SQLite (see docs/btree/NOTES.md section 9 for full table):
//   - No PGroup: no cross-cache page stealing; each cache isolated (drift #1)
//   - No circular LRU: doubly-linked list with head/tail pointers (drift #3)
//   - dirtyTail pointer for O(1) spill victim (replaces pSynced, drift #19)
//   - No PgHdr/PgHdr1 split: single page struct (drift #5)
//   - No pcache2 plugin interface: direct implementation (drift #6)
//   - createFlag=0 dropped: fetch() handles lookup-only (drift #13)
//   - Max page check per-cache + global slab pressure (drift #14)

const defaultCacheSize = 5000
const defaultMaxReaders = 4

// pcache is the page cache.
type pcache struct {
	// apHash is a chained hash table mapping pgno -> *page, ported from SQLite's
	// PCache1.apHash (pcache1.c:200). A page is "in this cache" iff it is reachable
	// from apHash[pgno & (len(apHash)-1)] via page.hashNext. len(apHash) is always a
	// power of two so the bucket index is a mask, not a modulo. This replaces the
	// former Go map[uint32]*page and the two hot-path Go-map lookups it cost per
	// page touched (fetch + the release ghost-page re-probe). Closes NOTES.md §9
	// drift #2.
	apHash   []*page // hash buckets; head of each chain linked via page.hashNext
	nPage    int     // number of pages currently in apHash (was len(pc.pages))
	maxPages int     // maximum number of cached pages
	pageSize int     // size of each page in bytes
	// maxKey bounds every pgno in apHash from above (PCache1.iMaxKey,
	// pcache1.c:191): raised by hashInsert, lowered by truncate, so a
	// truncate above it is a no-op and one shaving the last few pages off
	// scans only the slots those pages can hash to.
	maxKey uint32

	// LRU list for clean pages (dirty pages are not evicted)
	lruHead     *page
	lruTail     *page
	nRecyclable int // unpinned clean pages in LRU; matches SQLite pcache1.c:197 nRecyclable

	// Dirty page list (doubly-linked, head = MRU, tail = LRU for spill)
	dirtyHead *page
	dirtyTail *page // oldest dirty page; spill victim search starts here
	nDirty    int

	// dataVersion and walHdr together identify the DB snapshot for which
	// this cache's pages are valid. On reuse from the pool, if EITHER value
	// differs from the current transaction, the cache is cleared.
	//
	// walHdr is the full WAL-index header snapshot, not just mxFrame:
	// mxFrame alone wraps after a checkpoint restart (ABA problem), and a
	// PEER PROCESS's restart never bumps this process's dataVersion, so the
	// salts (re-randomized on every restart) are the only signal that frame
	// numbers were recycled cross-process. dataVersion alone is insufficient
	// because of a TOCTOU race: the WAL mxFrame is updated inside
	// pager.commit() but dataVersion is incremented afterward. A reader
	// starting between these two points would see the new header but old
	// dataVersion, matching a stale cache. Checking both eliminates both
	// failure modes. (In-process mode synthesizes a salt-less header, where
	// dataVersion covers every local commit by itself.)
	//
	// Matches SQLite pager.c:3246-3267 (pagerBeginReadTransaction — pager_reset
	// only if change-counter changed) and pPager->iDataVersion (pager.c:1776).
	dataVersion uint64
	walHdr      WalIndexHdr
	walMaxFrame uint32

	// minFrame is the snapshot's WAL lookup floor (nBackfill+1 for slot 1-4
	// readers, walMaxFrame+1 for slot-0 readers), captured at BeginRead like
	// SQLite's pWal->minFrame (wal.c:3239) and refreshed on EVERY BeginRead
	// (not just on clear): a reader re-entering on slot 0 must raise the
	// floor so a peer's WAL restart cannot serve new-generation frames into
	// this snapshot. 0 means "fall back to the live frontier" (writer /
	// uncached paths via pager.readerMinFrame).
	minFrame uint32

	// dbSize is the database size in pages for the snapshot this cache serves
	// (WalIndexHdr.nPage, captured cross-process at BeginRead). Reader page/
	// overflow bound checks use this instead of the process-global
	// pager.dbSize — which only the writer refreshes — so a live reader
	// accepts pages a peer allocated after this process opened. Set in
	// lockstep with walMaxFrame at every snapshot-establish site.
	//
	// Mirrors SQLite's per-connection pPager->dbSize, recomputed each read
	// transaction from sqlite3WalDbsize() == pWal->hdr.nPage (wal.c:3672,
	// pager.c:5448 pagerPagecount). 0 means "fall back to pager.dbSize"
	// (in-process mode / empty WAL — matching pagerPagecount's file-size
	// fallback at pager.c:3300).
	dbSize uint32

	useSlab bool // resolved once at creation; true when slab allocator is active

	// purgeable controls whether the cache can evict pages.
	// When false (InMemory databases), pages are never evicted and the
	// cache can grow beyond maxPages. Matches SQLite's pcache1.bPurgeable.
	purgeable bool

	// pFree is a per-cache list of reusable page structs with data buffers.
	// In non-slab mode, initBulk() pre-allocates up to 20 pages from the heap
	// (marked isBulkLocal=true). In slab mode, initBulk is a no-op (SQLite
	// disables bulk init when SQLITE_CONFIG_PAGECACHE is set). Pages also
	// accumulate in pFree during clear() for reuse across transactions.
	// Matches SQLite pcache1.c:201 (pFree), pcache1.c:297-330 (pcache1InitBulk),
	// pcache1.c:434-438 (tries pFree first), pcache1.c:470-475 (isBulkLocal→pFree).
	bulkInit bool // true after initBulk() has been called
	pFree    []*page

	// xStress is invoked when the cache is full and all clean pages are
	// exhausted. It should write the dirty page to WAL and call makeClean.
	// Modeled after SQLite's xStress in pcache.c.
	xStress func(p *page) error

	// szSpill is the spill threshold: xStress fires when page count exceeds
	// szSpill. 0 means use maxPages as the threshold.
	szSpill int

	// BEGIN ENCRYPTION
	// codecScratch is a page-sized scratch buffer used by the reader path
	// (pager.getPageReader + wal.readFrame via getPageReader) to hold
	// plaintext while the encrypted page is decrypted. Allocated lazily on
	// first use when a codec is installed. Safe as a single shared buffer
	// per cache because read transactions are single-goroutine: one tx
	// owns one pcache and issues reads sequentially.
	codecScratch []byte
	// codecAEAD holds the nonce/AAD scratch for reader-side codec calls.
	// Same threading rules as codecScratch (per-tx pcache is
	// single-goroutine). Embedded by value so the slice headers returned
	// by aad[:]/nonce[:] point at heap memory owned by the pcache,
	// avoiding per-call escape into the cipher.AEAD interface.
	codecAEAD aeadScratch
	// END ENCRYPTION
}

// DRIFT: newPcache pre-sizes hash to capacity; SQLite always seeds exactly 256 buckets See docs/btree/NOTES.md#drift-130-newpcache-hash-table-pre-sized-to-capacity
func newPcache(pageSize, maxPages int, purgeable bool) *pcache {
	if maxPages <= 0 {
		maxPages = defaultCacheSize
	}
	return &pcache{
		// Seed apHash from maxPages rounded up to a power of two (floor 256, the
		// same floor pcache1ResizeHash uses, pcache1.c:543). Sizing the table to
		// the configured cache up front avoids the early doublings a cache would
		// otherwise pay while filling. The hash still grows via resizeHash if a
		// hard-create burst pushes nPage past nHash (load factor 1.0).
		apHash:    make([]*page, hashSizeFor(maxPages)),
		maxPages:  maxPages,
		pageSize:  pageSize,
		purgeable: purgeable,
		// useSlab defaults to false (sync.Pool mode). Callers that want slab
		// mode (btree.Open with UsePageSlab) override this after creation.
	}
}

// minHashSize is the smallest apHash table size, matching SQLite's
// pcache1ResizeHash floor (pcache1.c:543: "if( nNew<256 ) nNew = 256").
const minHashSize = 256

// hashSizeFor returns the smallest power of two >= n that is also >= minHashSize.
// Used to seed apHash so pgno & (nHash-1) is a valid bucket mask.
func hashSizeFor(n int) int {
	sz := minHashSize
	for sz < n {
		sz <<= 1
	}
	return sz
}

// hashFind returns the cached page with the given pgno, or nil if not cached.
// It is the read-only half of the bucket probe shared by fetch/create — a single
// chained-bucket walk, with no LRU or pin side effects.
// Matches SQLite pcache1FetchNoMutex step 1 (pcache1.c:1009-1010).
func (pc *pcache) hashFind(pgno uint32) *page {
	for p := pc.apHash[pgno&uint32(len(pc.apHash)-1)]; p != nil; p = p.hashNext {
		if p.pgno == pgno {
			return p
		}
	}
	return nil
}

// hashInsert links p at the head of its bucket chain, marks it in-cache, and
// bumps nPage. The caller must have established (via hashFind) that pgno is not
// already present. Resizes the table first when the load factor would reach 1.0,
// matching SQLite's pre-insert check (pcache1.c:894: "if( nPage>=nHash )
// pcache1ResizeHash").
func (pc *pcache) hashInsert(p *page) {
	if pc.nPage >= len(pc.apHash) {
		pc.resizeHash()
	}
	h := p.pgno & uint32(len(pc.apHash)-1)
	p.hashNext = pc.apHash[h]
	pc.apHash[h] = p
	p.inCache = true
	pc.nPage++
	if p.pgno > pc.maxKey {
		pc.maxKey = p.pgno
	}
}

// hashRemove unlinks p from its bucket chain, clears its in-cache state, and
// decrements nPage. After this returns p.inCache is false and p.hashNext is nil,
// so a later release() will not re-add it to the LRU (the ghost-page guard).
// Matches SQLite pcache1RemoveFromHash (pcache1.c:601-613).
func (pc *pcache) hashRemove(p *page) {
	h := p.pgno & uint32(len(pc.apHash)-1)
	pp := &pc.apHash[h]
	for *pp != p {
		pp = &(*pp).hashNext
	}
	*pp = p.hashNext
	p.hashNext = nil
	p.inCache = false
	pc.nPage--
}

// resizeHash doubles the bucket count and rehashes every page into the new
// table. Triggered when nPage would reach nHash (load factor 1.0). Power-of-two
// sizing keeps pgno & (nHash-1) a valid mask. Matches SQLite pcache1ResizeHash
// (pcache1.c:535-567).
func (pc *pcache) resizeHash() {
	nNew := len(pc.apHash) * 2
	if nNew < minHashSize {
		nNew = minHashSize
	}
	apNew := make([]*page, nNew)
	mask := uint32(nNew - 1)
	for _, head := range pc.apHash {
		for p := head; p != nil; {
			next := p.hashNext
			h := p.pgno & mask
			p.hashNext = apNew[h]
			apNew[h] = p
			p = next
		}
	}
	pc.apHash = apNew
}

// fetch retrieves a page from the cache, or returns nil if not cached.
// The lookup is a single chained-bucket walk (no Go-map hash), matching
// SQLite pcache1FetchNoMutex (pcache1.c:1009-1018): on a hit, pin the page
// and, if it is clean, splice it out of the LRU (pcache1PinPage).
func (pc *pcache) fetch(pgno uint32) *page {
	p := pc.hashFind(pgno)
	if p != nil {
		p.pinCount++
		if !p.dirty {
			pc.lruRemove(p)
