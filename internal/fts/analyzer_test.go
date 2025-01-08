package fts

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// terms extracts just the term strings, dropping positions, for readability.
func terms(toks []Token) []string {
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.Term
	}
	return out
}

func TestAnalyze_Latin(t *testing.T) {
	got := Analyze("The quick, brown FOX!")
	assert.Equal(t, []string{"the", "quick", "brown", "fox"}, terms(got))
}

func TestAnalyze_Positions(t *testing.T) {
	got := Analyze("alpha beta gamma")
	require.Len(t, got, 3)
	assert.Equal(t, Token{"alpha", 0}, got[0])
	assert.Equal(t, Token{"beta", 1}, got[1])
	assert.Equal(t, Token{"gamma", 2}, got[2])
}

func TestAnalyze_DropsPunctuationAndWhitespace(t *testing.T) {
	got := Analyze("  hello --- world ...  ")
	// Punctuation/whitespace tokens are skipped and positions stay contiguous.
	assert.Equal(t, []string{"hello", "world"}, terms(got))
	assert.Equal(t, uint32(0), got[0].Pos)
	assert.Equal(t, uint32(1), got[1].Pos)
}

func TestAnalyze_Cyrillic(t *testing.T) {
	got := Analyze("Привет Мир")
	assert.Equal(t, []string{"привет", "мир"}, terms(got))
}

func TestAnalyze_CaseFold(t *testing.T) {
	// Full case folding, not ToLower: ß -> ss, full-width -> ascii via NFKC.
	assert.Equal(t, []string{"strasse"}, terms(Analyze("Straße")))
	assert.Equal(t, []string{"apple"}, terms(Analyze("Ａｐｐｌｅ")))
}

func TestAnalyze_NFKCComposedEqualsDecomposed(t *testing.T) {
	composed := Analyze("café")              // é = U+00E9
	decomposed := Analyze("café")      // e + combining acute
	assert.Equal(t, terms(composed), terms(decomposed))
	assert.Equal(t, []string{"café"}, terms(composed))
}

