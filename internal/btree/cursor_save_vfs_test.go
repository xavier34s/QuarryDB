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

