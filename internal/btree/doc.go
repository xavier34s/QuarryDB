// Package btree implements an embedded, crash-safe, ordered key-value database
// engine in pure Go, closely following SQLite's design for the B-tree, pager,
// WAL, and transaction subsystems.
//
// # Architecture
//
// The engine is structured around four core components, mirroring SQLite internals:
//
//   - Page format: Fixed-size pages with SQLite-compatible cell layout
//   - Pager: Manages page cache, reads/writes pages, coordinates with WAL
//   - WAL (Write-Ahead Log): Provides crash-safe durability with WAL mode
//   - B-tree: Ordered key-value storage with variable-length keys and values
//
// # File Layout
//
