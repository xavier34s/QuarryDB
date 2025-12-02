package btree

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"path/filepath"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBalanceNonroot_FillFactor is the spec success metric for the
// balance_nonroot 3-sibling redistribution port (btree.c:8248-9030). It reuses
// the balance_quick harness (walkLeavesForFill / reportFillStats /
// leafFillStats, btree_balance_quick_test.go) so before/after numbers are
// directly comparable to the measurement in
// quarrydb-tests:docs/quarrydb/btree/plans/2026-05-23-balance-nonroot-3sibling.md.
//
// The "random" workload is the home turf of 3-sibling redistribution: every
// split that touches a low-fill neighbour re-packs that neighbour too, so the
// long low-fill tail of the old 2-way splitter (min 8.7%, 631 leaves) is
// eliminated and avg fill rises. Thresholds are conservative (the plan targets
// ~0.75 avg; we assert ≥0.72 to leave headroom for the omitted editPage/rekey
// micro-optimisations).
func TestBalanceNonroot_FillFactor(t *testing.T) {
	const (
		pageSize = 1024
		nRows    = 5000
		valSize  = 80
	)

	cases := []struct {
		name    string
		fillKey func(i int) []byte
		// minAvgFill / maxLeaves / minMinFill are asserted only when set (>0).
		minAvgFill float64
		maxLeaves  int
		minMinFill float64
		// requireNonroot asserts balanceNonroot actually fired on this workload.
		requireNonroot bool
	}{
		{
			name: "random",
			fillKey: func(i int) []byte {
				rng := rand.New(rand.NewSource(int64(i) * 2862933555777941757))
				k := make([]byte, 4)
				binary.BigEndian.PutUint32(k, rng.Uint32())
				return k
			},
			minAvgFill:     0.72,
			maxLeaves:      560,
			minMinFill:     0.30,
			requireNonroot: true,
		},
		{
			// Descending keys = always leftmost insert: the adversarial case for
			// any left-biased B-tree. Even SQLite (WITHOUT ROWID index btree, same
			// params) packs this to only ~42.5% payload across 831 leaves — the
			// leftmost leaf repeatedly re-splits and its right neighbours never
			// refill. Our balance_nonroot port matches SQLite's 831 leaves exactly
			// and improves the 2-way baseline from avg 0.434 / 999 leaves to
			// 0.52 / 831. The threshold is set to "beats the 2-way baseline and
			// matches SQLite's leaf count", not the random-case 0.72 (unreachable
			// here for SQLite too). See plan §"Measurable success criteria".
			name: "sequential_reverse",
			fillKey: func(i int) []byte {
				k := make([]byte, 4)
				binary.BigEndian.PutUint32(k, uint32(nRows-i))
				return k
			},
			minAvgFill:     0.50, // base 2-way: 0.434; SQLite: ~0.425 payload
			maxLeaves:      850,  // base 2-way: 999; SQLite: 831
			requireNonroot: true,
		},
		{
			// Strict low/high alternation forces a 3-page gather on nearly every
			// split. SQLite (same params) reaches ~59.5% payload across 629 leaves;
			// our port reaches ~0.65 / 666 leaves, vs the 2-way baseline 0.505 /
			// 857. Threshold = beats baseline, approaches SQLite.
			name: "interleaved",
			fillKey: func(i int) []byte {
				k := make([]byte, 4)
				var v uint32
				if i%2 == 0 {
					v = uint32(i / 2)
				} else {
					v = uint32(nRows - i/2)
				}
				binary.BigEndian.PutUint32(k, v)
				return k
			},
			minAvgFill:     0.62, // base 2-way: 0.505; SQLite: ~0.595 payload
			maxLeaves:      720,  // base 2-way: 857; SQLite: 629
