package durability

import (
	"context"
	"fmt"

	"github.com/xavier34s/QuarryDB/v2/internal/btree"
)

// FlushMode represents how to flush data during idle periods
type FlushMode string

const (
	FlushModeCheckpointPassive  FlushMode = "CHECKPOINT_PASSIVE"
