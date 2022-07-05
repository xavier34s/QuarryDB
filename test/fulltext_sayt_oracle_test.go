package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	quarrydb "github.com/xavier34s/QuarryDB/v2"
	"github.com/stretchr/testify/require"
)

// TestFtsSayt_FieldScopeOracle checks $fields scoping against an independent
// reference: 400 documents over three indexed fields, each missing, a string
// or an array of 1-3 strings, queried under five scopes with nine clause kinds
// (term, phrase, phrase-prefix, prefix, anchored term / phrase / prefix /
// phrase-prefix). The reference evaluates every clause per field element, so
// it does not share positionsOf / postingTF with the engine the way the
// driver/probe differential does. Every element holds at least one token;
// token-less elements are covered by the root package's scoring oracle.
func TestFtsSayt_FieldScopeOracle(t *testing.T) {
	rng := &oracleRand{s: 7}
	vocab := []string{"a", "b", "c", "ab"}
	fields := []string{"f0", "f1", "f2"}
	type doc struct {
		id    string
		elems [3][][]string // per field, per array element, its terms
	}
	var docs []doc
	var jsons []string
	for i := 0; i < 400; i++ {
		d := doc{id: fmt.Sprintf("d%03d", i)}
		js := fmt.Sprintf(`{"id":%q`, d.id)
		for f := 0; f < 3; f++ {
			kind := rng.Intn(3) // 0 missing, 1 string, 2 array
			if kind == 0 {
				continue
			}
			ne := 1
			if kind == 2 {
				ne = 1 + rng.Intn(3)
			}
			var strs []string
			for e := 0; e < ne; e++ {
				nt := 1 + rng.Intn(3)
				var terms []string
				for k := 0; k < nt; k++ {
					terms = append(terms, vocab[rng.Intn(len(vocab))])
				}
				d.elems[f] = append(d.elems[f], terms)
				strs = append(strs, fmt.Sprintf("%q", strings.Join(terms, " ")))
			}
			if kind == 1 {
				js += fmt.Sprintf(`,%q:%s`, fields[f], strs[0])
			} else {
				js += fmt.Sprintf(`,%q:[%s]`, fields[f], strings.Join(strs, ","))
			}
