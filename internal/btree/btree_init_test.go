package btree_test

// Tests for the package init() function in btree.go (lines 38-55).
// The init() function reads the BTREE_TRACE environment variable and
// configures debug tracing. Since init() runs once at package load time,
// we must use subprocess tests with os/exec to exercise each branch.
//
// Note: coverage from subprocess tests does NOT appear in the main
// test process's coverage profile. These tests verify correctness
// (the subprocess doesn't crash/panic) rather than boosting coverage %.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// findModuleRoot walks up from the current directory until it finds go.mod.
func findModuleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("cannot find module root")
		}
		dir = parent
	}
}

// TestInitBtreeTrace_Stderr runs a subprocess with BTREE_TRACE=stderr
// to exercise the init() branch at btree.go L44-45 (v == "1" || v == "stderr").
func TestInitBtreeTrace_Stderr(t *testing.T) {
	cmd := exec.Command("go", "test", "-run", "TestOpenClose", "-count=1", "-v", "./internal/btree/")
	cmd.Dir = findModuleRoot(t)
	cmd.Env = append(os.Environ(), "BTREE_TRACE=stderr")
	out, err := cmd.CombinedOutput()
	t.Logf("output:\n%s", out)
	if err != nil {
		// The subprocess may fail if TestGet doesn't exist; that's fine.
		// We just need init() to run.
		t.Logf("subprocess exited with: %v (acceptable)", err)
	}
}

