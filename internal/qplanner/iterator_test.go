package qplanner

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// TestCursorSource_Get_And_AppendSeekKey covers the helper methods on
// CursorSource (iterator.go:42-56) that weren't exercised by direct unit
// tests before.
func TestCursorSource_Get_And_AppendSeekKey(t *testing.T) {
	db, ns := coverageBtree(t, "cs_methods", []string{"x", "y"})
	rtx, err := db.BeginRead()
	require.NoError(t, err)
	defer func() { _ = rtx.Rollback() }()

	cs := &CursorSource{Tx: rtx, Ns: ns}

	t.Run("get_hit", func(t *testing.T) {
		xkey := anyenc.AppendAnyValue(nil, "x")
