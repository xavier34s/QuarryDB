# Mappings

Cross-references between quarrydb's Go btree port and upstream SQLite C, used to track porting coverage and intentional drift.

For prose-level drift analysis (cell formats, page layouts, missing features, architectural differences), see [`internal/btree/NOTES.md`](../../internal/btree/NOTES.md). The mapping files here track function-level coverage; NOTES.md explains *why* the divergences exist.

## Files

Hand-edited (tracked):

- **`go_to_sqlite.json`** — forward map, the source of truth. Each Go function gets a list of SQLite cites + a free-form note for drift.
- **`sqlite_skip.json`** — grouped rationale for SQLite functions deliberately not ported (deprecated features, divergent designs, inlined helpers, etc.).
