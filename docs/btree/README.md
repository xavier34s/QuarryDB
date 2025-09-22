# btree docs

Documentation for the embedded btree/pager/wal engine in [`internal/btree/`](../../internal/btree/) — a Go port of SQLite's storage layer (`btree.c`, `pager.c`, `wal.c`, `pcache.c`, `pcache1.c`, plus selected SHM helpers).

## Start here

- **[NOTES.md](NOTES.md)** — comprehensive drift catalog vs upstream SQLite. Section markers (e.g. "§20, drift 3") are the citation form used in source comments.
- **[UPSTREAM.md](UPSTREAM.md)** — last-verified SQLite + SQLCipher upstream versions; bump when re-syncing.
