package query

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseModifierRejectsMalformedFieldPaths(t *testing.T) {
	cases := []string{
		`{"$set":{"":1}}`,
		`{"$set":{"a..b":1}}`,
		`{"$unset":{".a":""}}`,
		`{"$inc":{"a.":1}}`,
		`{"$rename":{"old":""}}`,
		`{"$rename":{"a..b":"c"}}`,
		`{"$pop":{"":1}}`,
		`{"$push":{"a..b":1}}`,
		`{"$pull":{"":1}}`,
		`{"$pullAll":{"a.":[1]}}`,
		`{"$addToSet":{"..":[1]}}`,
	}
	for _, mod := range cases {
		t.Run(mod, func(t *testing.T) {
			_, err := ParseModifier(mod)
			require.Error(t, err)
			assert.True(t, strings.Contains(err.Error(), "empty"), "want empty-path diagnostic, got %v", err)
		})
	}
}
