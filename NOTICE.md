# Third-Party Notices

QuarryDB is licensed under the MIT License (see [LICENSE.md](LICENSE.md)). Its
storage engine derives from two upstream projects, noted below.

Per-site provenance is tracked in
[`docs/btree/mappings/`](docs/btree/mappings/) and cited inline in
`internal/btree/`. Pinned upstream versions:
[`docs/btree/UPSTREAM.md`](docs/btree/UPSTREAM.md).

---

## SQLite — Public Domain

QuarryDB's btree, pager and WAL are a Go implementation aligned with SQLite's
design. The on-disk format is our own and is not SQLite-compatible.

SQLite's source is released into the public domain by its authors, so no
attribution is required. It is recorded here for transparency.

> The author disclaims copyright to this source code. In place of
> a legal notice, here is a blessing:
>
> * May you do good and not evil.
> * May you find forgiveness for yourself and forgive others.
> * May you share freely, never taking more than you give.

SQLite is a trademark of Hipp, Wyrick & Company, Inc. QuarryDB is not
affiliated with or endorsed by them.

---

## SQLCipher — BSD-3-Clause

QuarryDB's optional page-level encryption is an independent Go implementation
following design conventions established by SQLCipher. **No SQLCipher source
code is included, translated, or linked.**

**Reused** — conventions, re-implemented from scratch:

* reserved-tail page overhead, 16-byte aligned;
* the page-1 plaintext-prefix rule, keeping the DB header readable before key
  derivation;
