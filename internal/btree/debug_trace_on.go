//go:build debugtrace

package btree

import (
	"log"
	"os"
)

const debugTrace = true

var debugTraceLog *log.Logger
