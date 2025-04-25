/*
Ported from SQLite: pagesize.test
Source: test/pagesize.test

Test scenario:
Tests database operations across all valid page sizes {512, 1024, 2048, 4096,
8192, 16384, 32768, 65536}. For each page size: creates a database, inserts
rows with large random values (creating overflow pages), tests transaction
rollback, verifies data survives close/reopen, performs bulk inserts and
deletes with rollback verification, and runs integrity checks throughout.

Deviations from original:
- pagesize-1.*: Skipped — tests PRAGMA page_size behavior (our page size is set via Options)
- pagesize-2.$PGSZ.0.*: Skipped — tests :memory: databases (out of scope)
- pagesize-2.$PGSZ.30, .40: Skipped — tests PRAGMA temp.page_size (temp databases out of scope)
- pagesize-3.*: Skipped — tests PRAGMA page_size rejection during read tx (PRAGMA behavior)
- Original uses {512, 2048, 4096, 8192}; we test all valid sizes including {1024, 16384, 32768, 65536}
- VACUUM step skipped (out of scope); delete is done directly
- Random values use deterministic seed per sub-test instead of SQLite's random()
*/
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

// Port of pagesize-2.$PGSZ.1-17 (lines 100-191 in pagesize.test)
// Original: For each page size, create DB, insert 3 rows with random large
// values, test rollback of bulk insert, integrity check, reopen, insert to
// 192 rows, test rollback of bulk delete, integrity check, actually delete,
// delete all, final integrity check.
func TestSqlite_PageSize_2(t *testing.T) {
	pageSizes := []uint32{512, 1024, 2048, 4096, 8192, 16384, 32768, 65536}

	for _, pgsz := range pageSizes {
		t.Run(fmt.Sprintf("pgsz=%d", pgsz), func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "test.db")
			rng := rand.New(rand.NewSource(int64(pgsz)))

			// Step 1: Open DB with specific page size
			db, err := testOpen(t, dbPath, Options{PageSize: pgsz})
