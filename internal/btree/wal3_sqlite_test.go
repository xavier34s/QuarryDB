/*
Ported from SQLite: wal3.test
Source: test/wal3.test

Test scenario:
Tests WAL mode behavior when a rollback or savepoint rollback occurs,
verifying that WAL-index hash tables are correctly maintained. Populates
a large table (4018 rows with 800-byte values in a 1024-byte page-size
database) within a single transaction, then repeatedly updates single rows,
inserts 100 rows in a transaction that is rolled back, and verifies data
integrity. Also tests crash recovery by copying DB+WAL files and reopening.

Deviations from original:
  - wal3-1.0: SQLite uses doubling INSERT...SELECT FROM t1 to build 4018 rows.
    Adapted as a simple loop inserting 4018 rows sequentially with unique
    800-byte values. PRAGMA auto_vacuum=off, synchronous=normal,
    wal_autocheckpoint=0 have no direct equivalents; auto_vacuum is off by
    default, and we use DisableAutoCheckpoint to prevent checkpoint during test.
    WAL frame count check replaced with WAL file size check (approximate).
  - wal3-1.$i.2 through wal3-1.$i.4: "Second connection" simulated by closing
    and reopening the database (which triggers WAL recovery).
  - wal3-1.$i.5 through wal3-1.$i.7: File copy for crash recovery testing
    preserved as-is.
  - wal3-1.$i.3 and wal3-1.$i.6: SQLite reads the updated row via SQL
    "SELECT x FROM t1 WHERE rowid=$i". Our API uses Get with the integer key.
  - wal3-2.*: Skipped — do_multiclient_test with checkpoint coordination
    (aReadMark[] slot management). SQLite-internal WAL locking protocol.
  - wal3-3.*: Skipped — xSync counting via testvfs VFS shim.
  - wal3-5.*: Skipped — WAL recovery locking protocol via testvfs.
  - wal3-6.*: Skipped — aReadMark[] read-lock slot management via testvfs.
  - wal3-7.*: Skipped — reader snapshot interleaving via testvfs xShmLock.
  - wal3-9.*: Skipped — aReadMark[] slot exhaustion (50+ connections).
  - wal3-10.*: Skipped — do_multiclient_test + CREATE INDEX.
*/
package btree

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// aString generates a unique string of length n, mimicking SQLite's a_string(n).
// Each call increments a counter and repeats "${counter}." to fill n bytes.
func aString(counter int, n int) []byte {
	pattern := fmt.Sprintf("%d.", counter)
	buf := make([]byte, n)
	for i := 0; i < n; {
		i += copy(buf[i:], pattern)
	}
	return buf
}

// wal3CopyFile copies src to dst. If src doesn't exist, does nothing.
func wal3CopyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		return // file may not exist
	}
	defer in.Close()
	out, err := os.Create(dst)
	require.NoError(t, err)
	defer out.Close()
	_, err = io.Copy(out, in)
	require.NoError(t, err)
}

