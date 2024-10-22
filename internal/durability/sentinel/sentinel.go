package sentinel

import (
	"context"
	"fmt"
	"os"
	"sync"
	"syscall"
)

var (
	osStat     = os.Stat
	osOpenFile = os.OpenFile // returns *os.File (WriteString needed)
	osRemove   = os.Remove
)

const lockFileSuffix = ".lock"

var pid = fmt.Sprintf("%d", syscall.Getpid())

type SentinelTracker struct {
	path    string
	mu      sync.Mutex
	isDirty bool // Track dirty state to avoid unnecessary syscalls
}

func New(dbPath string) *SentinelTracker {
	sentinelPath := dbPath + lockFileSuffix
	tracker := &SentinelTracker{
		path: sentinelPath,
	}

	return tracker
}

func (s *SentinelTracker) OnOpen(ctx context.Context) (dirty bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, err = osStat(s.path)
	if err == nil {
		s.isDirty = true
		return true, nil
	}
	if os.IsNotExist(err) {
		s.isDirty = false
		return false, nil
	}
