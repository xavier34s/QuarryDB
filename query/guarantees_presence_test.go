package query

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestGuaranteesPresence(t *testing.T) {
	tests := []struct {
		name  string
		cond  any
		field string
		want  bool
	}{
		// Presence guaranteed: every matching doc carries the field.
		{"equality", `{"a":1}`, "a", true},
		{"equality string", `{"a":"x"}`, "a", true},
		{"gt", `{"a":{"$gt":5}}`, "a", true},
		{"gte", `{"a":{"$gte":5}}`, "a", true},
		{"range both sides", `{"a":{"$gt":1,"$lt":5}}`, "a", true},
		// Ordering ops are type-bracketed: a missing field (null) is outside any
		// non-null operand's bracket, so $lt/$lte guarantee presence too.
		{"lt", `{"a":{"$lt":5}}`, "a", true},
		{"lte", `{"a":{"$lte":5}}`, "a", true},
		{"lt string", `{"a":{"$lt":"x"}}`, "a", true},
		// {"$gt":null} matches nothing at all — vacuously present.
		{"gt null", `{"a":{"$gt":null}}`, "a", true},
		{"in non-null", `{"a":{"$in":[1,2,3]}}`, "a", true},
		{"guaranteed among many fields", `{"a":1,"b":2}`, "b", true},
		// An explicit null is present: predicates that admit it while rejecting
		// a missing field still guarantee presence.
		{"exists true", `{"a":{"$exists":true}}`, "a", true},
		{"exists true with range", `{"a":{"$exists":true,"$gt":1}}`, "a", true},
		{"type null", `{"a":{"$type":"null"}}`, "a", true},
		{"type string", `{"a":{"$type":"string"}}`, "a", true},
		{"ne null", `{"a":{"$ne":null}}`, "a", true},
		{"nin with null", `{"a":{"$nin":[null,1]}}`, "a", true},
		{"not eq null", `{"a":{"$not":{"$eq":null}}}`, "a", true},

		// NOT guaranteed: a doc missing the field can match, so a sparse index on
		// the field would drop rows.
		{"unconstrained", `{"a":1}`, "b", false},
		{"exists false", `{"a":{"$exists":false}}`, "a", false},
		{"equality to null", `{"a":null}`, "a", false},
		{"ne", `{"a":{"$ne":5}}`, "a", false},
		{"in with null", `{"a":{"$in":[1,null]}}`, "a", false},
		{"nin", `{"a":{"$nin":[5]}}`, "a", false},
		{"not", `{"a":{"$not":{"$gt":5}}}`, "a", false},
		// {"$gte":null} / {"$lte":null} match null and missing.
