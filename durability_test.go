package quarrydb

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
)

// The idle flush must keep running after the context passed to Open is
// cancelled: callers open a DB with a call-scoped context and keep the
