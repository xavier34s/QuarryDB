package query

import (
	"bytes"
	"sort"
	"strings"

	"github.com/xavier34s/QuarryDB/v2/anyenc"
	"github.com/xavier34s/QuarryDB/v2/internal/parser"
)

// modifierOps is the modifier grammar's operator vocabulary as data: the
// single source of truth for modifier recognition. parseModRoot dispatches
// through it and ModifierOperators exports it — so the parser, its errors,
// and the advertised vocabulary cannot drift apart.
var modifierOps = map[string]func(key []byte, val *anyenc.Value) (Modifier, error){
	"$set":      newSetModifier,
	"$unset":    newUnsetModifier,
	"$inc":      newIncModifier,
	"$rename":   newRenameModifier,
	"$pop":      newPopModifier,
	"$push":     newPushModifier,
	"$pull":     newPullModifier,
	"$pullAll":  newPullAllModifier,
	"$addToSet": newAddToSetModifier,
}

// ModifierOperators returns the operator vocabulary accepted by the modifier
// parser — every top-level '$'-key ParseModifier recognizes, sorted and with
// the leading '$'. The slice is a fresh copy: callers may keep or mutate it.
// Use it to advertise the grammar (docs, error payloads) instead of
// hand-copying the list.
func ModifierOperators() []string {
	res := make([]string, 0, len(modifierOps))
	for name := range modifierOps {
		res = append(res, name)
	}
	sort.Strings(res)
	return res
}

func MustParseModifier(modifier any) Modifier {
	res, err := ParseModifier(modifier)
	if err != nil {
		panic(err)
	}
	return res
}

// ParseModifier parses an update modifier document. Rejections are reported
// as *ParseError with Source "modifier"; see ParseError.
func ParseModifier(modifier any) (Modifier, error) {
	if m, ok := modifier.(Modifier); ok {
		return m, nil
	}

	v, err := parser.Parse(modifier)
	if err != nil {
		return nil, err
	}
	m, err := parseModRoot(v)
	if err != nil {
		return nil, withSource(err, "modifier")
	}
	return m, nil
}

func parseModRoot(v *anyenc.Value) (m Modifier, err error) {
	if v.Type() != anyenc.TypeObject {
		return nil, &ParseError{Reason: "modifier must be an object"}
	}
