//go:build js && wasm

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
)

// MemFS implements a purely in-memory filesystem.
// Safe for concurrent use.
type MemFS struct {
	mu    sync.RWMutex
	files map[string]*fileData
}

type fileData struct {
	mu      sync.RWMutex
	data    []byte
	mode    fs.FileMode
	modTime time.Time
	isDir   bool
}

func (m *MemFS) ensureInit() {
	if m.files == nil {
		m.files = make(map[string]*fileData)
	}
}

func (m *MemFS) OpenFile(name string, flag int, perm fs.FileMode) (quarrydb.File, error) {
	name = filepath.Clean(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureInit()

	fd, exists := m.files[name]
	if !exists {
		if flag&os.O_CREATE == 0 {
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
		}
		// Auto-create parent directories for O_CREATE.
		dir := filepath.Dir(name)
		if dir != "." && dir != "/" {
			for _, seg := range mkdirSegments(dir) {
				if _, ok := m.files[seg]; !ok {
					m.files[seg] = &fileData{isDir: true, mode: 0755, modTime: time.Now()}
				}
			}
		}
		fd = &fileData{mode: perm, modTime: time.Now()}
		m.files[name] = fd
	} else if flag&os.O_EXCL != 0 && flag&os.O_CREATE != 0 {
		return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrExist}
	}

	if flag&os.O_TRUNC != 0 {
		fd.mu.Lock()
		fd.data = fd.data[:0]
		fd.mu.Unlock()
	}

	return &memFile{name: name, fd: fd}, nil
}

func (m *MemFS) MkdirAll(path string, perm fs.FileMode) error {
	path = filepath.Clean(path)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureInit()

	for _, seg := range mkdirSegments(path) {
		if fd, ok := m.files[seg]; ok {
			if !fd.isDir {
