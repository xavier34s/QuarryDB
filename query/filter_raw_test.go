package query

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// TestFilterOkRawParity asserts the RawFilter contract: whenever OkRaw reports
// handled=true, its verdict must equal Ok on the parsed document — across
// nested paths, arrays (both as values and as path containers, where the raw
// walk must fall back), missing fields, and compressed roots.
func TestFilterOkRawParity(t *testing.T) {
	docs := []string{
		`{"id":1,"a":50,"b":25,"name":"alice","tags":["x","y"],"addr":{"city":"berlin","zip":"10x"},"n":null}`,
		`{"id":2,"a":-3.5,"b":0,"name":"bob","tags":[],"addr":{"city":"paris"}}`,
		`{"id":3,"a":"50","name":"","tags":["z"],"addr":{"deep":{"deeper":7}}}`,
		`{"id":4,"tags":[{"k":1},{"k":2}],"arr":[[1,2],[3]]}`,
		`{"id":5,"a":true,"b":false,"empty":{},"addr":{"city":null}}`,
		`{"id":6}`,
		`{"id":7,"a":[1,2,3],"b":{"0":"zero"}}`,
	}
	conds := []any{
		`{"a":50}`,
		`{"a":{"$gt":10}}`,
		`{"a":{"$lt":0}}`,
		`{"a":{"$in":[50,"50",true]}}`,
		`{"a":{"$in":[null,50]}}`, // null member matches a missing field
		`{"n":{"$in":[null]}}`,
		`{"a":{"$exists":true}}`,
		`{"a":{"$exists":false}}`,
		`{"name":{"$ne":"alice"}}`,
		`{"addr.city":"berlin"}`,
		`{"addr.deep.deeper":{"$gte":7}}`,
		`{"addr.city":{"$type":"null"}}`,
		`{"tags":"x"}`,
		`{"tags.0":"x"}`,     // array container on path: raw walk must fall back
		`{"tags.k":1}`,       // array of objects on path
		`{"arr.0.1":2}`,      // nested arrays on path
		`{"b.0":"zero"}`,     // numeric KEY on an object (not an array index)
		`{"$and":[{"a":{"$gte":10}},{"b":{"$lte":30}}]}`,
		`{"$or":[{"a":50},{"name":"bob"}]}`,
		`{"$nor":[{"a":50},{"name":"bob"}]}`,
		`{"a":{"$not":{"$eq":50}}}`,
		`{"$or":[{"tags.0":"x"},{"a":50}]}`, // partially lazy Or
		`{"missing.path.deep":{"$exists":false}}`,
		`{"n":null}`,
	}

	parser := &anyenc.Parser{}
	sp := syncpool.NewSyncPool(0)

	for _, docJSON := range docs {
		v, err := anyenc.ParseJson(docJSON)
		if err != nil {
			t.Fatalf("parse doc %s: %v", docJSON, err)
		}
		plain := v.MarshalTo(nil)
		compressed, _ := v.MarshalCompressed(nil, nil)
		for _, cond := range conds {
			f := MustParseCondition(cond)
			rf, isRaw := f.(RawFilter)
			if !isRaw {
				continue
			}
			for enc, doc := range map[string][]byte{"plain": plain, "compressed": compressed} {
				buf := sp.GetDocBuf()
				parsed, perr := parser.ParseOwned(plain)
				if perr != nil {
					t.Fatalf("reparse doc %s: %v", docJSON, perr)
				}
				want := f.Ok(parsed, buf)

				decoded, derr := buf.Parser.DecodedDoc(doc)
				if derr != nil {
					t.Fatalf("decode doc %s: %v", docJSON, derr)
