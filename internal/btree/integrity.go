package btree

// IntegrityCheck validates the internal consistency of the database, modeled
// after SQLite's sqlite3BtreeIntegrityCheck (btree.c:10705-11274).
//
// It verifies:
//   - Every page is referenced exactly once (no orphans, no double-refs)
//   - Freelist structure is consistent with header counts
//   - B-tree page types are valid
//   - Cell pointers are within bounds and cells don't overlap
//   - Keys are in sorted order on leaf pages
//   - Interior page children all have equal depth
//   - Overflow chains have the expected number of pages
//   - Fragmentation byte count matches actual gaps

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
)

// IntegrityError is returned by IntegrityCheck when corruption is detected.
type IntegrityError struct {
	Errors []string
}

func (e *IntegrityError) Error() string {
	return strings.Join(e.Errors, "\n")
}

// integrityChecker holds state for a single integrity check run.
type integrityChecker struct {
	pager       *pager
	cache       *pcache // private reader cache (avoids racing with writerCache)
	walMaxFrame uint32
	nPages      uint32   // total database pages
	pageRef     []byte   // bit-packed: 1 bit per page
	usableSize  int      // pageSize - reservedSpace
	maxErrors   int      // stop after this many errors
	errors      []string // accumulated error messages

	// Context for error messages
	treeName string // current tree name (e.g., "master" or namespace name)
}

// getPage fetches a page using the checker's private reader cache.
func (ic *integrityChecker) getPage(pgno uint32) (*page, error) {
	return ic.pager.getPageReader(pgno, ic.walMaxFrame, ic.cache)
}

func (ic *integrityChecker) tooManyErrors() bool {
	return ic.maxErrors > 0 && len(ic.errors) >= ic.maxErrors
}

// DRIFT: integrity report() inverts mxErr==0 budget and omits per-message progress/interrupt hook See docs/btree/NOTES.md#drift-114-integrity-report-inverts-zero-error-budget-and-omits-progres
func (ic *integrityChecker) report(format string, args ...any) {
	if ic.tooManyErrors() {
		return
	}
	ic.errors = append(ic.errors, fmt.Sprintf(format, args...))
}

// isReferenced returns true if page pgno has been seen.
func (ic *integrityChecker) isReferenced(pgno uint32) bool {
	return ic.pageRef[pgno/8]&(1<<(pgno&7)) != 0
}

// setReferenced marks page pgno as referenced.
func (ic *integrityChecker) setReferenced(pgno uint32) {
	ic.pageRef[pgno/8] |= 1 << (pgno & 7)
}

// checkRef validates a page number, checks for double-reference, and marks it.
// Returns false if the page is invalid or already referenced.
func (ic *integrityChecker) checkRef(pgno uint32, context string) bool {
	if pgno < 1 || pgno > ic.nPages {
		ic.report("%s: invalid page number %d", context, pgno)
		return false
	}
	if ic.isReferenced(pgno) {
		ic.report("page %d: 2nd reference (%s)", pgno, context)
		return false
	}
	ic.setReferenced(pgno)
	return true
}

// checkList validates a freelist (isFreeList=true) or overflow chain (isFreeList=false).
// Port of SQLite's checkList() (btree.c:10705-10769).
// On an over-large trunk leaf-count, checkList now reports and continues to the
// next trunk (matching SQLite btree.c:10749-10778), and suppresses the trailing
// size/length mismatch line when an error was already reported during the walk
// (SQLite's nErrAtStart==pCheck->nErr guard, btree.c:10781). See historical
// docs/btree/NOTES.md#old-drift-checklist-unconditional-size-mismatch-report
func (ic *integrityChecker) checkList(isFreeList bool, firstPgno uint32, expected uint32) {
	if ic.tooManyErrors() {
		return
	}

	pgno := firstPgno
	count := uint32(0)
	// SQLite captures the error count before the walk (nErrAtStart) and only
	// emits the size/length mismatch if NO new errors were reported during the
	// walk (btree.c:10781 `N && nErrAtStart==pCheck->nErr`). This suppresses a
	// redundant wrong-count line when the chain was already flagged as corrupt
	// (e.g. an over-large trunk leaf count above).
	nErrAtStart := len(ic.errors)

	for pgno != 0 {
		if ic.tooManyErrors() {
			return
		}

		var context string
		if isFreeList {
			context = "freelist"
		} else {
			context = fmt.Sprintf("tree %s overflow", ic.treeName)
		}

		if !ic.checkRef(pgno, context) {
			return
		}
		count++

		pg, err := ic.getPage(pgno)
		if err != nil {
			ic.report("%s: unable to get page %d: %v", context, pgno, err)
			return
		}

		if isFreeList {
			// Trunk page: next-trunk at offset 0, leaf count at offset 4
			leafCount := binary.BigEndian.Uint32(pg.data[4:8])
			maxLeaves := uint32(ic.pager.freelistMaxLeaves())

			if leafCount > maxLeaves {
				// SQLite reports and continues to the next trunk rather than
				// aborting the freelist walk (btree.c:10749-10764). The bogus
				// leaf entries are NOT iterated and NOT counted toward `count`
				// (C does an extra N-- here, i.e. one phantom page, but skips
				// N-=n). Control falls through to the next-trunk pointer below.
				ic.report("freelist: leaf count %d too big on trunk page %d (max %d)", leafCount, pgno, maxLeaves)
				count++
			} else {
				for i := uint32(0); i < leafCount; i++ {
					if ic.tooManyErrors() {
						ic.pager.releasePage(pg)
						return
					}
					leafPgno := binary.BigEndian.Uint32(pg.data[8+i*4:])
					ic.checkRef(leafPgno, "freelist leaf")
					count++
				}
			}

			pgno = binary.BigEndian.Uint32(pg.data[0:4])
		} else {
			// Overflow page: next pointer at offset 0
			pgno = binary.BigEndian.Uint32(pg.data[0:4])
		}

		ic.pager.releasePage(pg)
	}

	if isFreeList {
		if count != expected && nErrAtStart == len(ic.errors) {
			ic.report("freelist: expected %d pages but found %d", expected, count)
		}
	} else {
		if count != expected && nErrAtStart == len(ic.errors) {
			ic.report("tree %s: overflow chain length is %d but should be %d", ic.treeName, count, expected)
		}
	}
}

// checkPageCoverage validates cell/freeblock coverage and fragmentation for a page.
// This implements SQLite's min-heap overlap/fragmentation check (btree.c:10793-11090).
//
// The heap entries use SQLite's encoding: (startByte << 16) | lastByte (inclusive).
// An implied first entry covers everything up to contentOffset-1 (header + cell
// pointer array + unallocated gap). Gaps between entries within the content area
// [contentOffset, usableSize) are counted as fragmentation.
// DRIFT: integrity freeblock walk: break-then-analyze, weaker ordering, extra runtime checks See docs/btree/NOTES.md#drift-113-integrity-freeblock-walk-and-coverage-diagnostics-diverge
func (ic *integrityChecker) checkPageCoverage(pg *page, context string, h []uint32) {
	// contentOffset is cellContentOff from the page header.
	// This is the start of the cell content area, NOT the end of the cell pointer array.
	// Validate against usableSize, matching SQLite's allocateSpace()
	// validation (btree.c lines 1843-1853).
	contentOffset, coErr := pg.contentAreaOffset(ic.usableSize)
	if coErr != nil {
		ic.report("%s: invalid cell content offset", context)
		return
	}

	// Walk freeblock chain and add to heap
	fb := int(pg.header.firstFreeBlk)
	for fb != 0 {
		if fb < contentOffset || fb > ic.usableSize-4 {
			ic.report("%s: freeblock offset %d out of range", context, fb)
			break
		}
		nextFb := int(binary.BigEndian.Uint16(pg.data[fb : fb+2]))
		fbSize := int(binary.BigEndian.Uint16(pg.data[fb+2 : fb+4]))
		if fbSize < 4 {
			ic.report("%s: freeblock at %d has invalid size %d", context, fb, fbSize)
			break
		}
		if fb+fbSize > ic.usableSize {
			ic.report("%s: freeblock at %d size %d extends off end of page", context, fb, fbSize)
			break
		}
		heapInsert(&h, (uint32(fb)<<16)|uint32(fb+fbSize-1))
		if nextFb != 0 && nextFb <= fb {
			ic.report("%s: freeblock chain is not ordered (offset %d followed by %d)", context, fb, nextFb)
			break
		}
		fb = nextFb
	}

	// Analyze the min-heap: detect overlaps and count fragmentation.
	// prev tracks the "implied first entry" covering [0, contentOffset-1].
