//go:build vfs && unix

package btree

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// emptyFileFakeIno reports one fixed, wrong inode for every zero-size file,
// the way macOS msdos volumes do (SQLite ticket #3260). Tests that use it
// also call modelUnstableEmptyInode, as the real detection is fstatfs.
type emptyFileFakeIno struct{ *os.File }

const fakeEmptyIno = 999999999

type fakeInoInfo struct {
	os.FileInfo
	sys *syscall.Stat_t
}

func (i fakeInoInfo) Sys() any { return i.sys }

func (f emptyFileFakeIno) Stat() (os.FileInfo, error) {
	info, err := f.File.Stat()
	if err != nil || info.Size() != 0 {
		return info, err
	}
	st := *info.Sys().(*syscall.Stat_t)
	st.Ino = fakeEmptyIno
	return fakeInoInfo{FileInfo: info, sys: &st}, nil
}

func modelUnstableEmptyInode(t *testing.T) {
	prev := emptyFileInodeUnstable
	emptyFileInodeUnstable = func(fileHandle) bool { return true }
	t.Cleanup(func() { emptyFileInodeUnstable = prev })
}

// stallingFile runs onStat after each Stat returns (the caller then holds
// that FileInfo; on an unstable volume the first stat of an empty file is
// unlocked and the second runs under unstableOpenMu) and onFirstWrite
// before its first WriteAt (a creator, holding the mutex, about to write
// page 1).
type stallingFile struct {
	emptyFileFakeIno
	onStat       func(n int32)
	onFirstWrite func()
	statN        atomic.Int32
	writeN       atomic.Int32
}

func (s *stallingFile) Stat() (os.FileInfo, error) {
	info, err := s.emptyFileFakeIno.Stat()
	if n := s.statN.Add(1); s.onStat != nil {
		s.onStat(n)
	}
	return info, err
