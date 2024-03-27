package query

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fastjson"
)

// TestParseError pins the structured rejection contract: every parse-rejection
// class comes back as a *ParseError whose Path locates the failing key inside
// the filter, whose Op names the operator at fault, and whose Reason is a
// self-contained human message — so a caller exposing the filter grammar to
// untrusted input can errors.As one type and build a precise bad-request
// instead of string-matching parser messages.
func TestParseError(t *testing.T) {
	for _, tc := range []struct {
		name       string
		json       string
		wantPath   string
		wantOp     string
		wantReason string // substring of Reason
		wantIs     error  // finer class sentinel, nil if none
	}{
		{
			name: "unknown operator on a field",
			json: `{"tags":{"$sizee":1}}`,
			wantPath: "tags.$sizee", wantOp: "$sizee",
			wantReason: "unknown operator: $sizee", wantIs: ErrUnknownOperator,
		},
		{
			name: "unknown operator at top level",
			json: `{"$contains":"x"}`,
			wantPath: "$contains", wantOp: "$contains",
			wantReason: "unknown operator", wantIs: ErrUnknownOperator,
		},
		{
			// $expr is an aggregation-only operator: internal/aggregate
			// intercepts it in $match before this parser runs. A plain Find
			// filter rejects it as a vocabulary miss.
			name: "aggregation $expr rejected in a plain filter",
			json: `{"$expr":{"$gt":["$a","$b"]}}`,
			wantPath: "$expr", wantOp: "$expr",
			wantReason: "unknown operator: $expr", wantIs: ErrUnknownOperator,
		},
		{
			name: "unknown operator under $and names the element index",
			json: `{"$and":[{"a":1},{"b":{"$foo":2}}]}`,
			wantPath: "$and.1.b.$foo", wantOp: "$foo",
			wantReason: "unknown operator", wantIs: ErrUnknownOperator,
		},
		{
			name: "unknown operator under $not",
			json: `{"a":{"$not":{"$contains":1}}}`,
			wantPath: "a.$not.$contains", wantOp: "$contains",
			wantReason: "unknown operator", wantIs: ErrUnknownOperator,
		},
		{
			name: "$and operand not an array",
			json: `{"$and":{}}`,
			wantPath: "$and", wantOp: "$and",
			wantReason: "$and must be an array",
		},
		{
			name: "$or operand not an array",
			json: `{"$or":1}`,
			wantPath: "$or", wantOp: "$or",
			wantReason: "$or must be an array",
		},
		{
			name: "$nor operand not an array",
			json: `{"$nor":1}`,
			wantPath: "$nor", wantOp: "$nor",
			wantReason: "$nor must be an array",
		},
		{
			name: "$and element not an object",
			json: `{"$and":[1]}`,
			wantPath: "$and.0",
			wantReason: "query filter must be an object",
		},
		{
			name: "field-level operator at top level",
			json: `{"$eq":1}`,
			wantPath: "$eq", wantOp: "$eq",
			wantReason: "operator $eq is not valid at the top level",
		},
		{
			name: "top-level operator in field position",
			json: `{"a":{"$and":[]}}`,
			wantPath: "a.$and", wantOp: "$and",
			wantReason: "operator $and is not valid in a field condition",
		},
