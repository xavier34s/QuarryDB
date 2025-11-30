package btree

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SnapshotHeaderCounters must be bounded by the reader's own snapshot on the
// MAX side: a commit that lands after the reader began is invisible to it,
// while the raised detection read (pager.readHeaderCounters) sees it. A
// regression that routes the snapshot read through the raised path returns
// the post-commit cookie here.
func TestSnapshotHeaderCounters_BoundedByReaderSnapshot(t *testing.T) {
	db := tempDB(t)

	tx, err := db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("a")
	require.NoError(t, err)
	tx.MarkDataChanged()
	tx.MarkSchemaChanged()
	require.NoError(t, tx.Commit())

	rtx, err := db.BeginRead()
	require.NoError(t, err)
	baseSC := rtx.DiskSchemaCookie()

	// Commit more DDL while the reader is open.
	tx, err = db.BeginWrite()
	require.NoError(t, err)
	_, err = tx.CreateNamespace("b")
	require.NoError(t, err)
	tx.MarkDataChanged()
	tx.MarkSchemaChanged()
