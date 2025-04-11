package btree

import (
	"bytes"
	"encoding/binary"
)

// balance.go — faithful port of SQLite's general balancer balance_nonroot()
// (../sqlitec/src/btree.c:8248-9030), specialised to quarrydb's index btree.
//
// SQLite's balance_nonroot gathers the over-full child plus up to two adjacent
// siblings (NB=3), pools all their cells together with the parent divider
// cells, recomputes the minimum number of output pages k ∈ {nOld-1, nOld,
// nOld+1}, packs each output page as full as it will go (then backs off the
// last one for balance), reassigns dividers into the parent, and frees/reuses
// pages. This is what produces SQLite's high, even page fill. quarrydb's
// previous splitter used a 2-way split (leafSplitPoint / interiorSplitPoint),
// which never gathered siblings and left a low-fill tail.
//
// The port mirrors SQLite section-for-section; every block cites the btree.c
// line it is derived from. The ONLY deviations from btree.c are the documented
// ones from quarrydb-tests:docs/quarrydb/btree/plans/2026-05-23-balance-nonroot-3sibling.md:
//
//  1. Index-btree only. quarrydb has no rowid / table-leaf path: page types are
//     only pageTypeLeafIdx / pageTypeIntIdx (page.go:77-80). SQLite's tree-wide
//     leafData (== intKeyLeaf) is therefore always 0. BUT quarrydb leaf cells
//     carry a value (key+value) whereas SQLite index-leaf cells carry only the
//     key, so the two are NOT interchangeable. The faithful mapping is:
//       - interior siblings  ->  SQLite "index-interior" (leafData==0, !leaf):
//         divider cells are pooled BETWEEN siblings ({leftChild, key}, with the
//         left child's rightChild folded into the divider's child slot, exactly
//         btree.c:8506-8511), redistributed as whole cells, and the boundary
//         cell at cntNew[i] is PROMOTED to the parent (the +1 skip on rebuild).
//       - leaf siblings      ->  SQLite "table-leaf" (leafData==1) for the SIZE
//         accounting: no divider cell is pooled between leaves, no +1 skip, and
//         the boundary cell at cntNew[i] STAYS as the first cell of the right
//         page. The divider promoted to the parent is a key-only COPY of that
//         boundary cell (quarrydb's existing sepKey = rightCells[0].key). This
//         is the only mechanically-correct choice given quarrydb's <,>= search
//         invariant (searchInterior, btree.go:907): a key equal to the divider
//         routes to the RIGHT child and must be findable in a leaf there, so a
//         divider is routing-only and the entry stays in the leaf. This is the
//         plan's deviation (2). Concretely the per-balance leafData flag is the
//         negation of "siblings are interior": leafDataLike := b.leaf.
//  2. rebuild*Page instead of editPage. quarrydb already has the wholesale
//     rebuildLeafPage / rebuildInteriorPage (btree.go:1648 / 1716) == SQLite's
//     rebuildPage (btree.c:7647), which is editPage's own fallback. We use it
//     for every output page rather than porting editPage's incremental
//     pageInsertArray/pageFreeArray two-pass (btree.c:7740-7983). This is the
//     plan's deviation (4). Because every source cell is fully materialised into
//     []cellData (with overflow bytes cloned) BEFORE any output page is written,
//     the two-pass abDone ordering (btree.c:8915-8952) is unnecessary — no
//     output write can clobber a not-yet-read source page. SQLite's apEnd[] /
//     ixNx[] machinery (btree.c:7594-7595), which only serves editPage's
//     in-place edits and rebuildPage's source-page corruption checks, is omitted
//     for the same reason.
//  3. No ptrmap / auto-vacuum (quarrydb has none): the ISAUTOVACUUM blocks
//     (btree.c:8692-8697, 8790-8830, 8986-8993) are dropped.
//  4. No PagerRekey ascending-pgno sort (btree.c:8713-8741): quarrydb has no
//     pager rekey primitive; this is a pure locality optimisation. Omitted
//     (accepted micro-drift; pages still come from the freelist/grow so order is
//     already roughly ascending).
//  5. No BTS_FAST_SECURE divider-copy-into-ovflspace (btree.c:8375-8385): no
//     secure-delete mode.
//  6. Cascade via insertSepIntoAncestor recursion instead of SQLite's balance()
//     do-loop unwinding the cursor stack (btree.c:9133-9256): quarrydb carries a
//     path []pathEntry, not a persistent write cursor. Semantically identical —
//     balance the parent next, up to the root.

const (
	// nbSiblings is SQLite NB (btree.c:7523): the maximum number of pages
	// involved in a single balance (NN=1 neighbour on each side + the page
	// itself). nbMaxOut is NB+2 (btree.c:8270 apNew[NB+2]): the pack loop may
	// briefly need up to two extra output pages before the back-off pass.
	nbSiblings = 3
	nbMaxOut   = nbSiblings + 2
)

// cellArray is the quarrydb analogue of SQLite's struct CellArray
// (btree.c:7588-7596), specialised to the wholesale-rebuild port. apCell/szCell
// (here: cells/sz) pool every cell to be redistributed, in order:
//
//   - interior siblings: all cells of old page 0, the first divider cell, all
//     cells of old page 1, the second divider, all cells of old page 2. The
//     divider cells carry {leftChild: oldPage.rightChild, key: parentDividerKey}
//     (btree.c:8506-8511).
//   - leaf siblings: all cells of old page 0, all cells of old page 1, all cells
//     of old page 2 — with NO divider cells interleaved (the leafData==1 form;
//     see deviation 1 above).
//
// SQLite's apEnd[]/ixNx[] source-end tracking (btree.c:7594-7595) is omitted:
// see deviation 2. cellData (btree.go:84) already carries {key, value,
// leftChild, overflowPg, rawCell}; collectLeafCells / collectInteriorCells
// (btree.go:1484 / 1589) produce these with leaf overflow cells preserved as
// rawCell passthrough — that IS SQLite's "include overflow cells in apCell[] in
// place" (btree.c:8466-8482).
type cellArray struct {
	cells []cellData // pooled cells (SQLite apCell[])
	sz    []int      // in-page byte size of cells[i], EXCLUDING the 2-byte cell
	//                  pointer (SQLite szCell[]); -1 means "not yet computed"
	//                  (SQLite uses 0 as the sentinel — we use -1 because a
	//                  legitimate cell can have a tiny but never-negative size).
	leaf       bool // sibling pages are leaves (leafCorrection = 4 if true)
	usableSize int  // pager usable page size (pageSize - reserved)
}

// cachedCellSize returns the in-page byte size of cells[n] (excluding the
// 2-byte cell pointer), computing and caching it lazily. Port of SQLite
// cachedCellSize / computeCellSize (btree.c:7619-7632). For a leaf pool the
// size is the leaf cell size (raw passthrough byte length when present, else
// the recomputed size); for an interior pool it is the interior cell size. Both
// account for overflow exactly as the on-page encoders do.
func (b *cellArray) cachedCellSize(n int) int {
	if b.sz[n] >= 0 {
		return b.sz[n]
	}
	c := &b.cells[n]
	var s int
	if b.leaf {
		if c.rawCell != nil {
			s = len(c.rawCell)
		} else {
			s = leafCellSizeWithOverflow(c.key, c.value, b.usableSize)
		}
	} else {
		s = interiorCellSizeWithOverflow(c.key, b.usableSize)
	}
	b.sz[n] = s
	return s
}

// injectedCell is the new cell that just over-filled the target child and must
// be redistributed along with the gathered siblings. It is quarrydb's analogue
// of SQLite's overflow cell on the over-full page (MemPage.apOvfl[0] at index
// aiOvfl[0]), which balance_nonroot pools at the right spot (btree.c:8466-8482).
// quarrydb has no on-page overflow-cell mechanism, so the driver passes the new
// cell here instead of writing an over-full page to disk; balanceNonroot injects
// it into the pool while reading the target sibling.
//
//	childSlot — parent child slot of the over-full target sibling (the slot the
//	            descent went through). The cell is injected while pooling the
//	            gathered sibling at this slot.
//	pos       — sorted insert position of the new cell within that sibling.
//	key       — the new cell key. For a LEAF injection it pairs with value as a
//	            leaf cell; for an INTERIOR injection it is the divider key.
//	value     — leaf injection only: the new leaf cell value (rawCell stays nil
//	            so it is encoded fresh, allocating an overflow chain if oversized).
//	interior  — true when injecting an interior divider (a child of the target
//	            interior sibling split); false for a leaf cell injection.
//	key2child — interior injection only: the divider's left child (leftPgno, the
//	            left half of the split child).
//	rightChild— interior injection only: the right half of the split child
//	            (rightPgno), which repoints the child formerly at pos.
type injectedCell struct {
	active     bool
	interior   bool
	childSlot  int
	pos        int
	key        []byte
	value      []byte
	key2child  uint32
	rightChild uint32
}

// balanceNonroot redistributes the cells of the over-full child at
// parentPg[parentIdx] across that child and up to two adjacent siblings, then
// rewrites the parent dividers. Faithful port of SQLite balance_nonroot
// (btree.c:8248-9030), specialised to quarrydb's index btree (see file header).
//
//	parentPg   — writable parent page (SQLite pParent). Caller retains its pin;
//	             balanceNonroot does NOT release it.
//	parentIdx  — slot in parentPg that the descent went through (SQLite
//	             iParentIdx == path[len-1].cellIdx). 0..cellCount; cellCount
//	             means the descent followed the parent's rightChild.
//	isRoot     — parentPg is the btree root (enables balance-shallower /
//	             balance-deeper of the parent on cascade).
//	parentPath — ancestors strictly above parentPg, for cascading the parent's
//	             own over-full state upward (SQLite's balance() do-loop;
//	             quarrydb recurses through insertSepIntoAncestor — deviation 6).
//	inject     — the new over-full cell to fold into the pool (see injectedCell);
//	             inject.active==false for a re-balance with no new cell.
//
// On the INSERT path the pooled cell count only ever grows (one cell was just
// added to the over-full child), so nNew ∈ {nOld, nOld+1} and the parent gains
// at most one net cell — it never shrinks, so the parent cannot become under-full
// from an insert. On the DELETE/merge path the new cell is absent
// (inject.active==false) so the pooled count only shrinks: nNew ∈ {nOld-1, nOld},
// k=nOld-1 is a genuine merge that frees the surplus page (Step 11,
// btree.c:9000-9004), and the parent loses a divider. The resulting parent
// under-fullness/emptiness is completed by completeMergeUpward after this returns
// (spec §4; see the rewriteParentAfterBalance OWNERSHIP note). This is exactly
// SQLite's design: ONE balancer for insert-split and delete-merge (btree.c:10010
// drives delete through the same balance() → balance_nonroot()).
func (bt *btree) balanceNonroot(parentPg *page, parentIdx int, isRoot bool, parentPath []pathEntry, inject injectedCell) error {
	bt.pager.balanceNonrootDispatchCount.Add(1)
	usableSize := bt.usablePageSize()

	// ---- Step 1: sibling selection + nxDiv (btree.c:8314-8334) --------------
	// quarrydb never holds on-page overflow cells on an interior page (the
	// parent is always rebuilt-to-fit or split before balanceNonroot is
	// re-entered), so SQLite's pParent->nOverflow is always 0 here and bBulk is
	// always 0. The arithmetic below is btree.c:8314-8334 with those constants
	// folded in.
	nCellParent := int(parentPg.header.cellCount)
	i := nCellParent // SQLite: i = pParent->nOverflow + pParent->nCell
	var nxDiv int
	if i < 2 {
		nxDiv = 0
	} else {
		if parentIdx == 0 {
			nxDiv = 0
		} else if parentIdx == i {
			nxDiv = i - 2
		} else {
			nxDiv = parentIdx - 1
		}
		i = 2
	}
	nOld := i + 1 // btree.c:8328

	// pRight (btree.c:8329-8334): the parent location holding the pointer to the
	// rightmost gathered sibling. In quarrydb terms it is either a parent
	// cell's leftChild (childSlot < nCellParent) or parentPg.rightChild
	// (childSlot == nCellParent). rightmostChildSlot is SQLite's
