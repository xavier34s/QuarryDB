package btree

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBackupWriterCacheBounded guards the page-1 spill-victim exclusion (see
// the page1-exclusion drift note in docs/btree/NOTES.md): backup copies and
// releases page 1 first, making it the oldest unpinned dirty page. pagerStress
// refuses page 1 without cleaning it, so a victim search that returned page 1
// wedged the spill permanently — nothing ever spilled and the destination
// writer cache grew to the full database size instead of staying bounded at
// CacheSize.
func TestBackupWriterCacheBounded(t *testing.T) {
	dir := t.TempDir()
	opts := DefaultOptions()
	opts.CacheSize = 64

	src, err := Open(filepath.Join(dir, "src.db"), opts)
	require.NoError(t, err)
	defer src.Close()

	stx, err := src.BeginWrite()
	require.NoError(t, err)
	ns, err := stx.CreateNamespace("data")
	require.NoError(t, err)
	fat := make([]byte, 400)
	for i := 0; i < 2000; i++ {
		require.NoError(t, stx.Put(ns, fmt.Appendf(nil, "key-%05d", i), fat))
	}
	require.NoError(t, stx.Commit())
	require.NoError(t, src.Checkpoint(CheckpointFull))
	require.Greater(t, src.DatabaseSize(), uint32(3*opts.CacheSize),
		"source must be several times larger than the cache to force spilling")

	dst, err := Open(filepath.Join(dir, "dst.db"), opts)
	require.NoError(t, err)
	defer dst.Close()

	b, err := dst.BackupInit(src)
	require.NoError(t, err)

	var spilled bool
