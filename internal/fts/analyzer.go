// Package fts implements the lexical full-text-search layer of quarrydb.
//
// The analysis pipeline turns a raw text field into a stream of positioned
// terms that the inverted index stores. It is deliberately small and
// dependency-light:
//
//	NFKC normalize  ->  Unicode case-fold  ->  UAX#29 word split  ->  CJK bigram
//
//   - NFKC (golang.org/x/text/unicode/norm) collapses full-width forms,
//     compatibility ligatures and combining-mark spelling differences so that
//     text typed on different platforms/IMEs matches.
//   - Case folding (golang.org/x/text/cases) is the locale-independent,
//     search-oriented equivalent of lower-casing (handles ß->ss, Turkish I,
//     final sigma, etc.). It is NOT plain strings.ToLower.
//   - UAX#29 word boundaries (github.com/rivo/uniseg) split spaced scripts
//     (Latin, Cyrillic, Greek, ...) into words. UAX#29 emits each CJK
//     ideograph/kana/Hangul syllable as its own token.
//   - CJK runs are re-assembled into overlapping bigrams ("東京都" -> "東京",
//     "京都"), which is the standard space-free-script strategy: a phrase query
//     over the bigrams recovers the original substring. A lone CJK character is
//     emitted as a unigram.
//
// Stemming and diacritic-folding are intentionally NOT done here (see DESIGN.md):
// quarrydb is a generic, multi-lingual document store, so we cannot assume a
// per-field language, and prefix search covers most of what stemming would.
package fts

import (
	"unicode"

	"github.com/rivo/uniseg"
	"golang.org/x/text/cases"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// Token is a single analyzed term together with its ordinal position in the
// field (0-based). Position counts emitted terms, not bytes or runes, and is
// what phrase / CJK-bigram adjacency checks compare.
type Token struct {
	Term string
	Pos  uint32
}

// Analyzer turns text into tokens. It reuses internal transformer state across
// calls, so a single Analyzer is cheap to call repeatedly but is NOT safe for
// concurrent use — give each goroutine its own (or pool them).
type Analyzer struct {
	fold      cases.Caser
	normalize transform.Transformer
	// scratch buffers reused across Append calls
	normBuf []byte
	cjkRun  []rune
}

// NewAnalyzer returns a ready-to-use Analyzer.
func NewAnalyzer() *Analyzer {
	return &Analyzer{
		fold:      cases.Fold(),
		normalize: norm.NFKC,
	}
}

// Analyze is a convenience wrapper that allocates a one-shot Analyzer. Hot paths
// should hold a reusable Analyzer and call Append instead.
