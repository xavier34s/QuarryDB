package quarrydb

import (
	"os"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

var (
	osStat   = os.Stat
	osRemove = os.Remove
)
