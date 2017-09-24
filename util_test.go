package quarrydb

import (
	"context"
	"os"
	"testing"
)

// skipIfInMemory skips a test that the in-memory backend cannot run; reason
// says why, in the caller's terms.
func skipIfInMemory(t testing.TB, reason string) {
	t.Helper()
	if os.Getenv("quarrydb_TEST_INMEMORY") == "1" {
		t.Skip(reason)
	}
}
