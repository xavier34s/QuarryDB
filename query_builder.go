package quarrydb

import (
	"sync"

	"github.com/xavier34s/QuarryDB/v2/query"
)

var qbPool = &sync.Pool{
	New: func() any {
		return &queryBuilder{}
	},
}
