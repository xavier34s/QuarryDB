package anyenc

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// invertedSkipCases enumerates every value kind that can appear (possibly
// nested) in an index-key field, so the length-only inverted-skip path
// (parseValue with c==nil) is exercised across all of them. These all FAILED
// before the inverted-tag length handling was added to parseValue.
func invertedSkipCases(t *testing.T) []*Value {
	t.Helper()
	// objectID cannot be produced from JSON, so build it via an arena. The arena
	// is not reset, so the returned value stays valid for the test's lifetime.
	a := &Arena{}
	return []*Value{
		a.NewObjectID(NewObjectID()),
		a.NewDateTimeMillis(1754413200123),
		a.NewDateTimeMillis(-62135596800000),
		MustParseJson(`123`),
		MustParseJson(`-456.75`),
		MustParseJson(`0`),
		MustParseJson(`"hello"`),
		MustParseJson(`""`),
		MustParseJson(`true`),
		MustParseJson(`false`),
		MustParseJson(`null`),
		MustParseJson(`[]`),
		MustParseJson(`[1,2,3]`),
		MustParseJson(`[1,"x",true,null]`),
		MustParseJson(`[[1,2],[3]]`),
		MustParseJson(`{"k":1}`),
		MustParseJson(`{"":4}`),
		MustParseJson(`{"a":{"b":2},"c":[1,2]}`),
	}
}

// TestInverted_OffsetAfter_FieldBytes_RoundTrip is the foundation gate (Group
// A1): an inverted field must be skippable by Tuple.OffsetAfter/FieldBytes,
// and FieldBytes must round-trip the inverted bytes exactly.
func TestInverted_OffsetAfter_FieldBytes_RoundTrip(t *testing.T) {
	marker := MustParseJson(`42`) // a trailing field so OffsetAfter(1) is interior
	for _, v := range invertedSkipCases(t) {
		v := v
		t.Run(v.String(), func(t *testing.T) {
			inv := Tuple{}.AppendInverted(v)
			full := append(Tuple{}.AppendInverted(v), Tuple{}.Append(marker)...)
