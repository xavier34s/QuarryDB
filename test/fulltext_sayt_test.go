package test

import (
	"fmt"
	"strings"
	"testing"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Search-as-you-type operators: a prefix clause scored as one merged term
// without an expansion cap, "phrase"* prefixes, ^ anchors and the $fields
// scope. See docs/full-text-search.md § Query syntax.

// ftsSaytQuery runs a $text query and asserts Count agrees with Iter.
func ftsSaytQuery(t *testing.T, coll quarrydb.Collection, text map[string]any) ([]string, []float64) {
	t.Helper()
	q := map[string]any{"$text": text}
	ids, scores := collectIter(t, coll.Find(q))
	n, err := coll.Find(q).Count(ctx)
	require.NoError(t, err)
	assert.Equal(t, len(ids), n, "Count diverged from Iter for %v", text)
	return ids, scores
}

func TestFtsSayt_PrefixCoversEveryCompletion(t *testing.T) {
	fx, coll := ftsOpsColl(t)
	defer fx.finish()
	// 70 distinct completions of tok*, well past the former 50-expansion cap;
	// the frequent "tokyo" (3 docs) must not crowd the rare ones out.
	var docs []string
	for i := 0; i < 70; i++ {
		docs = append(docs, fmt.Sprintf(`{"id":"t%02d","body":"tok%02dword filler"}`, i, i))
	}
	insertJSON(t, coll, docs...)
	ids, _ := ftsSaytQuery(t, coll, map[string]any{"$search": "tok*"})
	assert.Len(t, ids, 70+4, "a,b,d (tokyo), e (tokens) and the 70 tokNN docs")
}

func TestFtsSayt_PrefixScoredAsOneTerm(t *testing.T) {
	fx := newFixture(t)
	defer fx.finish()
	coll, err := fx.CreateCollection(ctx, "titles")
	require.NoError(t, err)
	require.NoError(t, coll.EnsureIndex(ctx, quarrydb.IndexInfo{Kind: quarrydb.IndexKindFulltext, Fields: []string{"name"}}))
	// "kart" is common (20 filler docs), "kanzenban" occurs once. Under
	// per-completion scoring the rare completion's IDF put C above B; as one
	// merged term both completions carry the same IDF, so B and C (same tf,
	// same length) score identically and A (shorter) comes first.
	docs := []string{
		`{"id":"A","name":"mario kart"}`,
		`{"id":"B","name":"mario kart 64"}`,
		`{"id":"C","name":"mario kanzenban edition"}`,
	}
	for i := 0; i < 20; i++ {
		docs = append(docs, fmt.Sprintf(`{"id":"k%02d","name":"kart racing %d"}`, i, i))
	}
	insertJSON(t, coll, docs...)
	ids, scores := ftsSaytQuery(t, coll, map[string]any{"$search": "mario ka*", "$defaultOperator": "and"})
	require.Equal(t, []string{"A", "B", "C"}, ids)
	assert.Greater(t, scores[0], scores[1])
	assert.Equal(t, scores[1], scores[2], "the rare completion must not outweigh the common one")

	// Two completions in one document add up as one term (tf 2), still one
	// contribution: the doc is not scored twice with two IDFs.
	insertJSON(t, coll, `{"id":"D","name":"kart kanzenban"}`)
	ids, scores = ftsSaytQuery(t, coll, map[string]any{"$search": "ka*"})
	assert.Equal(t, "D", ids[0])
	_ = scores
}

func TestFtsSayt_PhrasePrefix(t *testing.T) {
	fx, coll := ftsOpsColl(t)
	defer fx.finish()
	cases := []struct {
		search string
		want   []string
	}{
		{`"east tok"*`, []string{"a"}},                     // east tokyo (adjacent); b has tokyo east
		{`"tokyo ea"*`, []string{"b"}},                     // tokyo east
		{`"west tok"*`, []string{"d"}},                     // west tokyo
		{`"of aff"*`, []string{"e"}},                       // tokens of affection
		{`"east tokyo"*`, []string{"a"}},                   // whole last word is a stem of itself
		{`"east s"*`, []string{"c"}},                       // east side
		{`"bound tr"*`, []string{"a"}},                     // the phrase ends at the document end
		{`"tokyo tow"*`, []string{"d"}},                    // west tokyo tower
		{`"side st"* tokyo`, []string{"a", "b", "c", "d"}}, // OR with a plain term
		{`"east zz"*`, nil},                                // no completion
		{`"nosuch tok"*`, nil},                             // dead fixed term
	}
	for _, c := range cases {
		ids, _ := ftsSaytQuery(t, coll, map[string]any{"$search": c.search})
		assert.Equal(t, c.want, sortedIDs(ids), c.search)
	}
	// Required and excluded phrase-prefixes.
	ids, _ := ftsSaytQuery(t, coll, map[string]any{"$search": "tokyo", "$exclude": `"east tok"*`})
	assert.Equal(t, []string{"b", "d"}, sortedIDs(ids))
	ids, _ = ftsSaytQuery(t, coll, map[string]any{"$search": "tokyo", "$require": `"east tok"*`})
	assert.Equal(t, []string{"a"}, sortedIDs(ids))
	// A bare word analyzing to several tokens is a phrase-prefix too.
	insertJSON(t, coll, `{"id":"f","body":"a well-known fact"}`)
	ids, _ = ftsSaytQuery(t, coll, map[string]any{"$search": "well-kno*"})
	assert.Equal(t, []string{"f"}, sortedIDs(ids))
}

func TestFtsSayt_Anchored(t *testing.T) {
	fx, coll := ftsOpsColl(t)
	defer fx.finish()
	cases := []struct {
		search string
		want   []string
	}{
		{`^east`, []string{"a", "c"}},
		{`^tokyo`, []string{"b"}},
