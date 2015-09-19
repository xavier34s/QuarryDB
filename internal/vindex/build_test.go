package vindex

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// Every build of an index has an identity, persisted in its meta record
// and carried by every object opened for it; a compaction is a new build.
