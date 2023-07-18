//go:build vfs

package btree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

type failingWAL struct {
	File
	mu   sync.Mutex
	fail bool
}

func (f *failingWAL) WriteAt(b []byte, off int64) (int, error) {
	f.mu.Lock()
	fail := f.fail
	f.mu.Unlock()
	if fail {
		return 0, errors.New("injected WAL write fault")
	}
	return f.File.WriteAt(b, off)
}

// A write transaction that ends in the pager's error state — its commit's
// WAL write fails — ends its cursors and forgets them: the next write
// transaction's writes save none of them.
func TestCursorSave_FailedCommitForgetsCursors(t *testing.T) {
	var wal *failingWAL
