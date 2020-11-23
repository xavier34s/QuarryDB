package anyenc

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leavesString renders leaves as " | "-joined JSON, "missing" for nil, with
// a "@" suffix on positional leaves.
func leavesString(leaves []Leaf) string {
	parts := make([]string, len(leaves))
	for i, l := range leaves {
		if l.Value == nil {
			parts[i] = "missing"
		} else {
			parts[i] = l.Value.String()
		}
		if l.Positional {
			parts[i] += "@"
		}
	}
	return strings.Join(parts, " | ")
}

func TestAppendLeaves(t *testing.T) {
	cases := []struct {
		doc, path, want string
	}{
		// no array on the path: exactly Get's answer
		{`{"a":{"b":1}}`, "a.b", `1`},
		{`{"a":{"b":[1,2]}}`, "a.b", `[1,2]`},
		{`{"a":5}`, "a.b", `missing`},
		{`{}`, "a.b", `missing`},
		{`{"a":null}`, "a.b", `missing`},
		{`{"a":{"c":1}}`, "a.b", `missing`},
		{`{"a":[1,2]}`, "a", `[1,2]`},
		// array of objects: one leaf per element, in order
		{`{"a":[{"b":1},{"b":2}]}`, "a.b", `1 | 2`},
		{`{"a":[{"b":[1,2]}]}`, "a.b", `[1,2]`},
		{`{"a":[{"b":1},{"c":2}]}`, "a.b", `1 | missing`},
		{`{"a":[{"b":1},5,"s",null,[{"b":1}]]}`, "a.b", `1 | missing | missing | missing | missing`},
		{`{"a":[]}`, "a.b", `missing`},
		{`{"a":[1,2]}`, "a.b", `missing | missing`},
		// traversal repeats at every array level
		{`{"a":[{"b":[{"c":1},{"c":2}]}]}`, "a.b.c", `1 | 2`},
		{`{"a":[{"b":[{"c":[1,2]}]}]}`, "a.b.c", `[1,2]`},
		{`{"a":[{"b":{"c":[1,2]}},{"b":{"c":3}}]}`, "a.b.c", `[1,2] | 3`},
		{`{"a":[{"b":1},{"b":2}]}`, "a.b.c", `missing | missing`},
		{`{"a":[{"b":[1,2]}]}`, "a.b.c", `missing | missing`},
		{`{"a":[{"b":[]}]}`, "a.b.c", `missing`},
		// numeric segments index arrays and are keys on objects
		{`{"a":[{"b":1},{"b":2}]}`, "a.0.b", `1`},
		{`{"a":[{"b":1},{"b":2}]}`, "a.1.b", `2`},
