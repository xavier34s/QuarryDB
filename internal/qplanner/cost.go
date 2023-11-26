package qplanner

const (
	// Query Cost Weights. CostDocFetch is anchored at ~2.7 µs for a 4 KB
	// fetch+parse on a 50K-doc collection; the full-text and vector weights
	// below are calibrated against it. CostDocFetch is 2.4× CostScanDoc
	// (measured 1–3× by document size, see there); CostSeqRead prices one
	// sequential cursor step over an index entry (the brute-force vector scan
	// adds its own per-document decode on top).
	CostIndexSeek = 0.5  // Cost of a B-tree traversal to find a key (per bound/seek)
	CostDocFetch  = 3.0  // Cost of a random point lookup in the data B-tree (index -> data)
	CostSeqRead   = 0.1  // Cost of a sequential cursor step (index entry)
	CostFilter    = 0.5  // Cost of in-memory evaluation of a predicate
	CostSortSwap  = 0.25 // Cost of in-memory sort (includes re-fetch overhead after sorting)

	// CostScanDoc is the per-document cost of a filtered full scan's read: the
	// sequential page walk plus decompressing and decoding the document far
	// enough to reject it. The work grows with document size, so it sits far
	// above CostSeqRead: measured against the index path on the same data, a
	// random fetch costs about 3× a scanned document at ~700 B, 1.8× at 1 KB
	// with twenty fields and about 1× at 4 KB, so the index keeps winning up to
	// 35–100% selectivity. The value puts the break-even at 50%
	// (CostScanDoc + CostFilter = (CostDocFetch + CostFilter) / 2) and errs
