# Full-text search

quarrydb has a built-in full-text search (FTS) index for ranked text retrieval,
implemented as a btree-resident inverted index scored with BM25. It integrates
with the normal `Find()` query pipeline: a `$text` clause selects and ranks
candidates, ordinary filters and sorting apply on top, and each result carries
its relevance score.

- **Storage-resident** — the inverted index lives in the btree, so it's
  crash-safe, MVCC-consistent across readers, and multiprocess-safe for writes.
  No separate in-memory index to build or invalidate; a `$text` write commits
  atomically with the document.
- **Queried through `Find()`** — there is no separate search call; you express
  the query as `Find({"$text": {"$search": "..."}})` and combine it with any
  other filter, sort, limit, and offset.
- **Pure Go, no CGO, no dictionaries** — the analyzer is ~200 lines over
  `rivo/uniseg` + `golang.org/x/text`; it works across scripts out of the box.

## 1. Create a full-text index

Register an index of kind `IndexKindFulltext` over one or more text fields:

```go
err := coll.EnsureIndex(ctx, quarrydb.IndexInfo{
    Name:   "fts",                       // index name (auto-generated if empty)
    Kind:   quarrydb.IndexKindFulltext,
    Fields: []string{"title", "body"},   // the text fields to index (required)
})
```

`CreateIndex` errors if the index already exists; `EnsureIndex` is idempotent.
Creating the index on a non-empty collection backfills it from existing
documents. `Fields` is the only requirement; `FulltextParams` (per-field
`Weights`, BM25 `K1`/`B`) may be left nil.

A query's `$text` clause searches **all** of the index's fields together unless
it names some with `$fields` (see § Query syntax). Multiple fields are
concatenated with a position gap so a phrase can't match across a field
boundary. Nested paths work (`Fields: ["meta.note"]`), and a field holding an
array of strings is indexed element by element, each on its own position run.
Field order matters for one operator: `^` anchors at the document's first
token, so the field a search box anchors on (the title) goes first.

> **One text index per collection.** Like MongoDB, a collection is expected to
> have a single full-text index; a `$text` query uses the first one. To change
> the indexed fields, drop and recreate the index.

## 2. Document shape

Text lives in ordinary string fields — no special encoding. A document is
indexed if at least one of the index's fields holds text (string, or array of
strings); documents with no indexable text are simply skipped (and excluded from
the corpus statistics).

```go
coll.Insert(ctx,
    anyenc.MustParseJson(`{"id":"a","title":"Hindenburg","body":"zeppelin disaster, 1937"}`),
    anyenc.MustParseJson(`{"id":"b","title":"Boeing 247","body":"crashes into a mountain"}`),
    anyenc.MustParseJson(`{"id":"c","title":"東京","body":"東京都に住んでいる"}`),
)
```

Inserts are batched: pass many documents to one `Insert(...)` call (or do many
writes inside one `WriteTx`) so they share a single transaction — the FTS write
path buffers postings per-transaction and flushes each touched term once at
commit, so a batch is far cheaper than the same docs inserted one tx at a time.

### The analyzer

Each text field is run through a fixed pipeline:

```
NFKC normalize  →  Unicode case-fold  →  UAX#29 word split  →  CJK bigram
```

- **NFKC + case-fold** make matching robust across platforms/IMEs: full-width
  forms, compatibility ligatures, NFC/NFD spellings, and case all normalize
  (`Straße` ⇄ `strasse`, `Ａｐｐｌｅ` ⇄ `apple`). This is search-oriented folding,
  not `strings.ToLower`.
- **UAX#29** splits spaced scripts (Latin, Cyrillic, Greek, …) into words.
- **CJK bigrams** — runs of Han/Kana/Hangul are indexed as overlapping bigrams
  (`東京都` → `東京`, `京都`); a query is rewritten the same way. A lone CJK
  character is indexed as a unigram.

The analyzer is **multilingual by default** — no per-field language config. It
deliberately does **not** stem (it can't assume a language; prefix-style recall
covers most of that) and does **not** remove stop words (personal notes contain
queries like "to do" or "let it be"; stop words compress well under delta-coding
and BM25's IDF already down-weights them).

## 3. Query

A query becomes a full-text search when it contains a `$text` clause:

```go
// Ranked by relevance (BM25), most relevant first — the default order.
iter, err := coll.Find(`{"$text":{"$search":"zeppelin disaster"}}`).Limit(10).Iter(ctx)
```

The search is **bag-of-words** (OR) by default: a document matches if it contains
any query term, and its score is the sum of the per-term BM25 contributions, so
documents matching more (and rarer) terms rank higher. Everything else in the
filter is applied as a normal predicate on the ranked candidates:

```go
// $text + ordinary filters (implicit AND).
coll.Find(map[string]any{
    "$text":  map[string]any{"$search": "crash"},
    "year":   map[string]any{"$gte": 1940},
    "status": "open",
}).Limit(10).Iter(ctx)
```

`$search` accepts a `$language`/`$caseSensitive`/`$diacriticSensitive` companion
for MongoDB compatibility; they are currently accepted and ignored (the analyzer
is language-neutral).

### Query syntax

The `$search` string is split into clauses (the syntax follows SQLite FTS5):

| Clause | Matches |
|---|---|
| `word` | the term anywhere in the document |
| `"east tokyo"` | the terms adjacent and in order (phrase) |
| `tok*` | any term starting with `tok` (prefix) |
| `"east tok"*` | the phrase `east` followed by a term starting with `tok` (phrase-prefix) |
| `^east`, `^"east tokyo"` | the term / phrase at the document's first token (anchored) |
| `^tok*`, `^"east tok"*` | anchored prefix and phrase-prefix |

A `^` or `*` that is not attached to a word or phrase is dropped; a `*` inside the
quotes is ignored (the analyzer drops it); a doubled quote inside a phrase
(`""`, as in FTS5) is a literal quote, for the words that keep one (Hebrew
`צה"ל` is the phrase `"צה""ל"`). The operators are the ASCII `^`, `*` and `"`
only — full-width `＾＊＂` and typographic quotes are ordinary text. A word that
the analyzer splits into several terms (`well-known*`, a CJK run) is matched as
a phrase, so `well-known*` is the phrase-prefix `"well known"*` and `東京都*` is
the bigram phrase-prefix `"東京 京都"*`. `"`, `*` and `^` are the only inline
operators; an application builds `$search` from `FtsAnalyzeTerms` as the
search-as-you-type section does, so that typed punctuation never acts as one.

**A prefix is one term.** `tok*` is scored as a single term whose postings are
the merged postings of every vocabulary term starting with `tok`: per document
the completions' frequencies add up, and the IDF comes from the number of
documents holding *any* completion. A rare completion therefore never outweighs
a common one (`mario ka*` ranks "Mario Kart 64" with "Mario Kart", not behind a
document with the rare word "kanzenban"), and a document is scored once per
clause however many completions it holds. There is no cap on the expansion: a
prefix covers every completion, and costs what the completions' posting lists
cost. The expensive shape is a one-letter *stem*, whatever precedes it: `k*`,
`mario k*` and `"mario k"*` all walk every posting of every `k…` term (9 ms for
`m*` over 100k titles against 1.2 ms for `zel*`; a large share of a big body
index), so an application decides the minimum stem length it searches.
