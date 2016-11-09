package quarrydb

import (
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

func copyItem(buf *syncpool.DocBuffer, it item) item {
