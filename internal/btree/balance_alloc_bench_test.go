package btree

import (
	"encoding/binary"
	"path/filepath"
	"testing"
)

// numIVFCells approximates an IVF nlist for ~40k vectors (sqrt(n)-ish).
const numIVFCells = 196

// BenchmarkBalanceAlloc_IVFCellInterleaved reproduces the IVF-SQ :cell write
// path allocation profile. The :cell key is cellID‖label and the build loop
// iterates by label (build order), assigning each vector to its IVF cell — so
// inserts are INTERLEAVED across many cell prefixes, not globally ascending.
// That scatters inserts across many active rightmost-of-prefix leaves and drives
// the GENERAL balanceNonroot sibling-gather path (collectLeafCells x3 per balance
// + rewriteParentAfterBalance) — not the splitLeafRightmostAppend fast path a
// single ascending stream would hit. Records are ~772 bytes (4 + 768 int8, fits
// locally). Run with -benchmem / -memprofile to inspect the balance subtree.
func BenchmarkBalanceAlloc_IVFCellInterleaved(b *testing.B) {
	resetPageBufferPool()
	dir := b.TempDir()
	db, err := Open(filepath.Join(dir, "test.db"), Options{PageSize: 4096})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = db.Close() }()

