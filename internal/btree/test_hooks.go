//go:build !btreetesthooks

package btree

// walTestHooks gates test-only fault-injection hooks — the Go analog of
// SQLite's SQLITE_TEST-gated helpers. False in default builds so every
// hook check compiles away from production hot paths.
