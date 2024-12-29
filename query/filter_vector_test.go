package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/syncpool"
)

// Rule V: a vector is not a point on the scalar order.
//
// anyenc resolves cross-type comparisons on the type tag, and TypeVectorF32 (10)
// sorts above every scalar tag (null=1 .. compressedObjectS2=9). That made every
// ordering op against a vector — on either side — true for every document, so
// Find({"anyField":{"$lt":{"$vector":[0]}}}).Delete(ctx) emptied any collection
// with err=nil, no vector index required anywhere.
func TestComp_VectorIsNotOrdered(t *testing.T) {
	doc := anyenc.MustParseJson(`{"n":5,"s":"abc","tags":[1,2],"v":{"$vector":[1,2,3]}}`)
	buf := &syncpool.DocBuffer{}

	for _, tc := range []struct {
		name string
		cond string
		want bool
	}{
		// --- probe side: the stored value is the vector (the clause as filed) ---
		{"gt scalar vs vector field", `{"v":{"$gt":1}}`, false},
		{"gte scalar vs vector field", `{"v":{"$gte":1}}`, false},
		{"lt scalar vs vector field", `{"v":{"$lt":1}}`, false},
		{"lte scalar vs vector field", `{"v":{"$lte":1}}`, false},
		{"gt string vs vector field", `{"v":{"$gt":"zzz"}}`, false},
		{"lt bool vs vector field", `{"v":{"$lt":true}}`, false},

		// NOTE: the operand-side family ({"n":{"$lt":{"$vector":[..]}}}) is not here
		// because it no longer PARSES — see TestParse_VectorOperandNotOrderable. Its
		// eval-time guard, which is what protects hand-built filters, is exercised by
		// TestComp_VectorIsNotOrdered_HandBuilt.

		// --- equality stays byte equality: a vector IS comparable for $eq/$ne ---
		{"eq same vector", `{"v":{"$eq":{"$vector":[1,2,3]}}}`, true},
		{"eq different vector", `{"v":{"$eq":{"$vector":[9,9,9]}}}`, false},
		{"eq plain array vs packed vector", `{"v":{"$eq":[1,2,3]}}`, false},
		{"eq scalar vs vector", `{"v":{"$eq":1}}`, false},
		{"ne scalar vs vector", `{"v":{"$ne":1}}`, true},
		{"ne different vector", `{"v":{"$ne":{"$vector":[9,9,9]}}}`, true},
		{"ne same vector", `{"v":{"$ne":{"$vector":[1,2,3]}}}`, false},
		{"ne vector vs absent field", `{"nosuchfield":{"$ne":{"$vector":[1,2,3]}}}`, true},

		// --- $exists is unaffected ---
		{"exists on vector field", `{"v":{"$exists":true}}`, true},

		// --- the one behaviour Rule V WIDENS, pinned deliberately ---
		//
		// $not of a comparison the value cannot satisfy is true, so {"$not":{"$gt":1}}
		// on a vector field now matches (it did not before, when $gt itself matched).
		// This is MongoDB's type-bracketing semantics and it is correct: a vector is
		// not greater than 1, so it is not-greater-than-1. It requires the caller to
		// deliberately type $not, unlike the bug, which fired on a plain $gt.
		// Pinned so nobody "fixes" it back.
		{"not gt on vector field", `{"v":{"$not":{"$gt":1}}}`, true},
		{"not lt on vector field", `{"v":{"$not":{"$lt":1}}}`, true},
		{"not gt on a scalar field is unchanged", `{"n":{"$not":{"$gt":1}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := ParseCondition(tc.cond)
			require.NoError(t, err)
			assert.Equal(t, tc.want, f.Ok(doc, buf))
		})
	}
}
