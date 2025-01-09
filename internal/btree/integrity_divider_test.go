package btree

import (
	"encoding/binary"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestIntegrityCheck_DividerRange_PositiveRandom verifies that valid trees
// built via random insert / delete / update across several page sizes pass the
// strengthened divider-range check. This is the positive side of the proof:
// the new bound check does not produce false positives on healthy trees.
func TestIntegrityCheck_DividerRange_PositiveRandom(t *testing.T) {
	for _, pageSize := range []uint32{512, 1024, 4096} {
		pageSize := pageSize
		t.Run(fmt.Sprintf("pageSize=%d", pageSize), func(t *testing.T) {
			db := tempDBWithPageSize(t, pageSize)
			tx, err := db.BeginWrite()
			require.NoError(t, err)
			_, err = tx.CreateNamespace("t1")
			require.NoError(t, err)
			require.NoError(t, tx.Commit())

			rng := rand.New(rand.NewSource(int64(pageSize) * 7919))
			present := map[uint32]bool{}

			// Several rounds of mixed insert / delete / update with varying value
			// sizes (some forcing overflow), interleaved with integrity checks.
			for round := 0; round < 6; round++ {
				tx, err := db.BeginWrite()
				require.NoError(t, err)
				ns, err := db.getNamespaceLocked("t1")
				require.NoError(t, err)
				for op := 0; op < 400; op++ {
					k := uint32(rng.Intn(2000))
					key := binary.BigEndian.AppendUint32(nil, k)
					switch rng.Intn(3) {
					case 0, 1:
						valSize := rng.Intn(200)
						if rng.Intn(10) == 0 {
							valSize = pageSizeDependentBig(pageSize) // force overflow
						}
						require.NoError(t, tx.Put(ns, key, make([]byte, valSize)))
						present[k] = true
					case 2:
						if present[k] {
							require.NoError(t, tx.Delete(ns, key))
							delete(present, k)
						}
					}
				}
				require.NoError(t, tx.Commit())
				require.NoError(t, db.IntegrityCheck())
			}
		})
	}
}

func pageSizeDependentBig(pageSize uint32) int {
	// A value comfortably larger than maxLocalPayload to force overflow pages.
	return int(pageSize) * 3
}

// findInteriorPageWithCell walks the namespace tree and returns the page number
// of the first interior page that has >= 1 cell, along with that page's first
// divider key and its left child's largest key. Used to plant a precise
// divider-range violation.
func findFirstInterior(t *testing.T, bt *btree, pgno uint32) (interiorPgno uint32, ok bool) {
	t.Helper()
	pg, err := bt.getPage(pgno)
	require.NoError(t, err)
	if pg.header.isLeaf() {
		bt.pager.releasePage(pg)
		return 0, false
	}
	if pg.header.cellCount >= 1 {
		bt.pager.releasePage(pg)
