package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTextSearch(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []TextClause
	}{
		{"empty", "", nil},
		{"spaces", "   \t ", nil},
		{
			"bare words (should)",
			"east tokyo",
			[]TextClause{{Raw: "east", Op: TextShould}, {Raw: "tokyo", Op: TextShould}},
		},
		{
			// Inline +/- are NOT operators anymore — they are ordinary token text
			// (the analyzer drops the punctuation later). No false detection.
			"leading +/- are literal, not operators",
			"+east -crash tokyo",
			[]TextClause{
				{Raw: "+east", Op: TextShould},
				{Raw: "-crash", Op: TextShould},
				{Raw: "tokyo", Op: TextShould},
			},
		},
		{
			"negative number is a plain should term",
			"-9 degrees",
			[]TextClause{{Raw: "-9", Op: TextShould}, {Raw: "degrees", Op: TextShould}},
		},
		{
			"phrase",
			`"east tokyo" crash`,
			[]TextClause{
				{Raw: "east tokyo", Phrase: true, Op: TextShould},
				{Raw: "crash", Op: TextShould},
			},
		},
		{
			"prefix",
			"pre* east",
			[]TextClause{{Raw: "pre", Prefix: true, Op: TextShould}, {Raw: "east", Op: TextShould}},
		},
		{
			"star inside phrase is literal (not a prefix clause)",
			`"east tokyo*"`,
			[]TextClause{{Raw: "east tokyo*", Phrase: true, Op: TextShould}},
		},
		{
			"unterminated phrase consumes the rest",
			`"east tokyo`,
			[]TextClause{{Raw: "east tokyo", Phrase: true, Op: TextShould}},
		},
		{
			"phrase-prefix: star after the closing quote",
			`"east tok"* crash`,
			[]TextClause{
				{Raw: "east tok", Phrase: true, Prefix: true, Op: TextShould},
				{Raw: "crash", Op: TextShould},
			},
		},
		{
			"anchored word, phrase, prefix and phrase-prefix",
			`^east ^"east tokyo" ^tok* ^"east tok"*`,
			[]TextClause{
				{Raw: "east", Anchored: true, Op: TextShould},
				{Raw: "east tokyo", Phrase: true, Anchored: true, Op: TextShould},
				{Raw: "tok", Prefix: true, Anchored: true, Op: TextShould},
				{Raw: "east tok", Phrase: true, Prefix: true, Anchored: true, Op: TextShould},
			},
		},
		{
			"detached ^ and * are dropped",
			`^ east * ^* "" ^"" tokyo`,
			[]TextClause{{Raw: "east", Op: TextShould}, {Raw: "tokyo", Op: TextShould}},
		},
