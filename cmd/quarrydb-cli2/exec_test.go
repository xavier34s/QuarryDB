package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureStdout returns what fn prints: query results go straight to stdout.
func captureStdout(t *testing.T, fn func()) string {
	r, w, err := os.Pipe()
	require.NoError(t, err)
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	os.Stdout = orig
	require.NoError(t, w.Close())
	return <-done
}

// Test_ExecPrintsAllResults: the shell pages query results, a single -e
// command (pageSize 0) prints all of them.
func Test_ExecPrintsAllResults(t *testing.T) {
	require.NoError(t, openConn(filepath.Join(t.TempDir(), "test.db")))
	defer func() {
		conn.closeLastIter()
		require.NoError(t, conn.db.Close())
		conn = nil
	}()
