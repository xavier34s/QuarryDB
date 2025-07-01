package btree

import "encoding/binary"

// NamespaceSize is a physical-storage summary of a single namespace's B-tree.
// It is produced by walking every page of the tree, so it is O(pages) and
// reflects the namespace's snapshot as seen by the originating ReadTx.
type NamespaceSize struct {
	Pages         int // interior + leaf pages in the B-tree
	OverflowPages int // overflow-chain pages referenced by cells
	Entries       int // leaf cells (key/value pairs)
	PayloadBytes  int // sum of full key+value byte lengths across all entries
}

// TotalPages returns the total page count, including overflow pages. Multiply
// by DB.PageSize to get the namespace's on-disk footprint in bytes.
func (ns NamespaceSize) TotalPages() int {
	return ns.Pages + ns.OverflowPages
}

// NamespaceSize walks the namespace's B-tree and returns its physical size.
// Read-only; safe to call concurrently with the writer goroutine.
func (tx *ReadTx) NamespaceSize(ns *Namespace) (NamespaceSize, error) {
	if tx.closed {
		return NamespaceSize{}, ErrTxClosed
	}
	bt := &btree{
		pager:       tx.pager,
		cache:       tx.cache,
		rootPage:    ns.rootPage,
		walMaxFrame: tx.walHdr.mxFrame,
		writable:    tx.writable,
	}
	var res NamespaceSize
	if err := bt.walkSize(ns.rootPage, 0, &res); err != nil {
		return NamespaceSize{}, err
	}
	return res, nil
}

// walkSize recursively accumulates page and payload counts for the subtree
// rooted at pgno. depth guards against circular page references.
func (bt *btree) walkSize(pgno uint32, depth int, res *NamespaceSize) error {
	if depth > btCursorMaxDepth {
		return ErrCorrupt
	}
	pg, err := bt.getPage(pgno)
	if err != nil {
		return err
	}
	res.Pages++
