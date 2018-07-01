package quarrydb

import "github.com/xavier34s/QuarryDB/v2/internal/fts"

// fulltext_export.go exposes the full-text analyzer and scoring parameters so
// an application can split text exactly as the index does (query building,
// highlighting, an external BM25 oracle in tests).

// FtsAnalyzeTerms runs the full-text analyzer pipeline (NFKC + case folding +
// UAX#29 word boundaries + CJK bigrams) over text and returns the resulting
// terms in token order — the terms a $text clause over the same text would
